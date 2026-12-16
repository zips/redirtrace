// redirtrace follows redirect chains and reports what is wrong with them:
// loops, long chains, temporary redirects, downgrades to plain HTTP and dead ends.
// Standard library only.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const version = "0.1.0"

// Hop is one response in a chain.
type Hop struct {
	URL    string `json:"url"`
	Status int    `json:"status"`
}

// Trace is everything learned about one starting URL.
type Trace struct {
	Start    string   `json:"start"`
	Hops     []Hop    `json:"hops"`
	Final    string   `json:"final"`
	Problems []string `json:"problems"`
	Error    string   `json:"error,omitempty"`
}

// OK reports whether the chain has nothing worth fixing.
func (t Trace) OK() bool { return len(t.Problems) == 0 && t.Error == "" }

// Tracer follows redirects one hop at a time so every step can be recorded.
type Tracer struct {
	Client  *http.Client
	MaxHops int
}

// NewTracer returns a Tracer that never follows redirects on its own.
func NewTracer(timeout time.Duration, maxHops int) *Tracer {
	return &Tracer{
		MaxHops: maxHops,
		Client: &http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func isRedirect(status int) bool {
	return status == 301 || status == 302 || status == 303 || status == 307 || status == 308
}

// Trace follows the chain that starts at start.
func (t *Tracer) Trace(start string) Trace {
	if !strings.Contains(start, "://") {
		start = "https://" + start
	}
	result := Trace{Start: start, Hops: []Hop{}, Problems: []string{}}
	seen := map[string]bool{}
	current := start

	for {
		if seen[current] {
			result.Problems = append(result.Problems, "redirect loop back to "+current)
			break
		}
		seen[current] = true

		request, err := http.NewRequest(http.MethodGet, current, nil)
		if err != nil {
			result.Error = err.Error()
			break
		}
		request.Header.Set("User-Agent", "redirtrace/"+version)
		response, err := t.Client.Do(request)
		if err != nil {
			result.Error = err.Error()
			break
		}
		io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		response.Body.Close()
		result.Hops = append(result.Hops, Hop{URL: current, Status: response.StatusCode})

		if !isRedirect(response.StatusCode) {
			if response.StatusCode >= 400 {
				result.Problems = append(result.Problems, fmt.Sprintf("ends in HTTP %d", response.StatusCode))
			}
			break
		}
		location := response.Header.Get("Location")
		if location == "" {
			result.Problems = append(result.Problems, fmt.Sprintf("HTTP %d with no Location header", response.StatusCode))
			break
		}
		base, _ := url.Parse(current)
		target, err := base.Parse(location)
		if err != nil {
			result.Problems = append(result.Problems, "unreadable Location: "+location)
			break
		}
		if base.Scheme == "https" && target.Scheme == "http" {
			result.Problems = append(result.Problems, "downgrades from HTTPS to HTTP at "+target.String())
		}
		if response.StatusCode == 302 || response.StatusCode == 307 {
			result.Problems = append(result.Problems, fmt.Sprintf("temporary redirect (%d) at %s; use 301 or 308 if the move is permanent", response.StatusCode, current))
		}
		if len(result.Hops) >= t.MaxHops {
			result.Problems = append(result.Problems, fmt.Sprintf("gave up after %d redirects", t.MaxHops))
			break
		}
		current = target.String()
	}

	if n := len(result.Hops); n > 0 {
		result.Final = result.Hops[n-1].URL
		if redirects := n - 1; redirects > 1 && result.Error == "" {
			result.Problems = append(result.Problems, fmt.Sprintf("%d redirects in a row; link straight to %s", redirects, result.Final))
		}
	}
	return result
}

// TraceAll traces every URL using up to workers requests at once, keeping the input order.
func (t *Tracer) TraceAll(urls []string, workers int) []Trace {
	results := make([]Trace, len(urls))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < max(1, workers); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = t.Trace(urls[i])
			}
		}()
	}
	for i := range urls {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}

// ReadURLs returns the non-empty lines of r that are not comments.
func ReadURLs(r io.Reader) []string {
	var urls []string
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			urls = append(urls, line)
		}
	}
	return urls
}

// Print writes the human-readable report.
func Print(w io.Writer, traces []Trace) {
	for _, trace := range traces {
		mark := "ok  "
		if !trace.OK() {
			mark = "FIX "
		}
		fmt.Fprintf(w, "%s%s\n", mark, trace.Start)
		for i, hop := range trace.Hops {
			if i > 0 {
				fmt.Fprintf(w, "      -> %d %s\n", hop.Status, hop.URL)
			} else if len(trace.Hops) == 1 {
				fmt.Fprintf(w, "      %d, no redirect\n", hop.Status)
			} else {
				fmt.Fprintf(w, "      %d\n", hop.Status)
			}
		}
		if trace.Error != "" {
			fmt.Fprintf(w, "      ! %s\n", trace.Error)
		}
		for _, problem := range trace.Problems {
			fmt.Fprintf(w, "      ! %s\n", problem)
		}
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("redirtrace", flag.ContinueOnError)
	flags.SetOutput(stderr)
	file := flags.String("f", "", "read URLs from this file, one per line (- for standard input)")
	asJSON := flags.Bool("json", false, "print JSON")
	workers := flags.Int("c", 8, "how many URLs to check at once")
	maxHops := flags.Int("max", 10, "give up after this many redirects")
	timeout := flags.Duration("timeout", 10*time.Second, "time allowed for each request")
	showVersion := flags.Bool("version", false, "print the version")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: redirtrace [flags] URL...")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, version)
		return 0
	}

	urls := flags.Args()
	if *file == "-" {
		urls = append(urls, ReadURLs(stdin)...)
	} else if *file != "" {
		f, err := os.Open(*file)
		if err != nil {
			fmt.Fprintln(stderr, "redirtrace:", err)
			return 2
		}
		urls = append(urls, ReadURLs(f)...)
		f.Close()
	}
	if len(urls) == 0 {
		flags.Usage()
		return 2
	}

	traces := NewTracer(*timeout, *maxHops).TraceAll(urls, *workers)
	if *asJSON {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		encoder.Encode(traces)
	} else {
		Print(stdout, traces)
	}
	bad := 0
	for _, trace := range traces {
		if !trace.OK() {
			bad++
		}
	}
	fmt.Fprintf(stderr, "%d checked, %d to fix\n", len(traces), bad)
	if bad > 0 {
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
