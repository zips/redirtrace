# redirtrace

[![CI](https://github.com/zips/redirtrace/actions/workflows/ci.yml/badge.svg)](https://github.com/zips/redirtrace/actions/workflows/ci.yml)

Follow redirect chains and report what is wrong with them.

After a site migration or a URL clean-up, old links pile up into chains: one redirect pointing at another, a temporary redirect that should be permanent, a loop nobody noticed. Each one costs page speed and search ranking. redirtrace checks a list of URLs in parallel and shows every hop. Go, standard library only, one static binary.

The report looks like this:

```console
$ redirtrace -f old-urls.txt
ok  https://example.com/pricing
      200, no redirect
ok  https://example.com/plans
      301
      -> 200 https://example.com/pricing
FIX https://example.com/buy
      301
      -> 302 https://example.com/plans-2023
      -> 301 https://example.com/plans
      -> 200 https://example.com/pricing
      ! temporary redirect (302) at https://example.com/plans-2023; use 301 or 308 if the move is permanent
      ! 3 redirects in a row; link straight to https://example.com/pricing
3 checked, 1 to fix
```

## Install

```bash
go install github.com/zips/redirtrace@latest
```

Go 1.22 or newer.

## Use

```bash
redirtrace https://example.com/old-page      # one or more URLs
redirtrace -f urls.txt                       # a file, one URL per line; # starts a comment
cat urls.txt | redirtrace -f -               # or standard input
redirtrace -json -f urls.txt > report.json   # for scripts
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `-f FILE` | none | Read URLs from a file, or `-` for standard input |
| `-json` | off | Print JSON instead of text |
| `-c N` | 8 | How many URLs to check at once |
| `-max N` | 10 | Give up after this many redirects |
| `-timeout D` | 10s | Time allowed for each request |

The exit code is 1 when any chain needs fixing, so it can run in CI after a deploy.

## What it flags

| Problem | Why it matters |
| --- | --- |
| Two or more redirects in a row | Each hop adds a round trip; search engines may stop following |
| A temporary redirect (302 or 307) | Search engines keep the old URL indexed |
| HTTPS redirecting to plain HTTP | Visitors get a security warning or a blocked request |
| A redirect loop | The page never loads |
| A chain that ends in 4xx or 5xx | The redirect points at a dead page |
| A redirect with no `Location` header | The server is misconfigured |

A single permanent redirect is reported as ok.

## Limits

- It sends GET requests and follows HTTP redirects only. Redirects done in JavaScript or with a meta refresh tag are not seen.
- A temporary redirect is flagged every time, even where one is intended, such as a login bounce.

## Develop

```bash
go vet ./...
go test -race ./...
```

MIT licensed.
