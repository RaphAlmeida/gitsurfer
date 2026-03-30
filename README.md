<p align="center">
  <img src="logo.png" alt="GitSurfer" width="300"/>
</p>

# GitSurfer

![Go Version](https://img.shields.io/badge/Go-1.21+-00ADD8?style=flat&logo=go)
![Platform](https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey?style=flat)
![License](https://img.shields.io/badge/license-MIT-green?style=flat)

A fast, WAF-resilient penetration testing tool written in Go for reconnaissance and full reconstruction of exposed `.git` directories on web applications.

## Overview

When a web server exposes its `.git` directory, GitSurfer can map what is accessible and reconstruct the entire source code repository locally — even when directory listing is disabled, pack files are large, or the server has WAF protections in place.

GitSurfer assumes you have already confirmed the `.git` directory is exposed. There is no auto-detection phase.

## Features

- **Four commands**: recon, dump, rebuild, missing — covering the full workflow from discovery to reconstruction
- **Browser impersonation**: Chrome TLS fingerprinting via [surf](https://github.com/enetx/surf) to bypass WAF fingerprinting
- **Two-phase dump strategy**: directory listing enumeration first, then git object graph traversal — pack files are deferred to avoid blocking enumeration
- **Smart filtering**: objects already present in pack files are never requested as loose objects
- **Memory-efficient pack handling**: `.pack` files are never loaded fully into RAM — objects are read on demand via `io.ReaderAt`
- **Best-effort downloads**: timeouts, 404s, and 403s are handled gracefully — the tool always continues
- **Parallel workers**: configurable concurrency for fast downloads
- **Proxy support**: HTTP, HTTPS, SOCKS5
- **Retry with exponential backoff**: resilient against transient network failures and rate-limiting
- **Full report**: plain text summary with start time, end time, duration, and every success and failure with reason

## Installation

```bash
git clone https://github.com/yourname/gitsurfer
cd gitsurfer
go build -o gitsurfer .
```

Requires Go 1.21+.

## Usage

```
gitsurfer recon   <url>        # Light recon: probe known .git entry points and report accessibility
gitsurfer dump    <url>        # Full dump: reconstruct the repository as completely as possible
gitsurfer missing <directory>  # Analyse a local dump and re-download anything missing
gitsurfer rebuild <directory>  # Reconstruct the working tree from an existing local dump
```

### Examples

```bash
# Quick recon — check what is exposed
gitsurfer recon https://example.com/.git/

# Full dump with verbose output
gitsurfer dump https://example.com/.git/ -v

# Dump through a proxy with a custom session cookie
gitsurfer dump https://example.com/.git/ --proxy socks5://127.0.0.1:1080 --cookie "session=abc123"

# Slower, stealthier dump with throttling
gitsurfer dump https://example.com/.git/ --delay 500ms --jitter 300ms --workers 3

# A dump completed but some objects are missing — fetch what is absent
gitsurfer missing ./example.com --proxy socks5://127.0.0.1:1080

# Re-run working tree reconstruction after manually adding missing objects
gitsurfer rebuild ./example.com
```

## Flags

All flags are global and available on every subcommand.

| Flag | Default | Description |
|------|---------|-------------|
| `--timeout` | `0` | HTTP request timeout (`0` = no limit; TCP and header timeouts still apply) |
| `--retries` | `3` | Max retry attempts per file before skipping |
| `--delay` | `0` | Fixed delay between requests (e.g. `500ms`, `2s`) |
| `--jitter` | `0` | Max random jitter added to delay (e.g. `200ms`) |
| `--workers` | `10` | Number of parallel download workers |
| `--proxy` | | Proxy URL (`http://`, `https://`, `socks5://`) |
| `--header` | | Custom HTTP header, repeatable (e.g. `--header "X-Foo: bar"`) |
| `--cookie` | | Cookie string (e.g. `--cookie "session=abc123"`) |
| `-k`, `--insecure` | `false` | Ignore TLS errors (expired cert, self-signed, weak ciphers) |
| `-v`, `--verbose` | `false` | Verbose output — per-request details for `dump`/`recon`, per-directory breakdown for `rebuild` |
| `-o`, `--output` | `<hostname>` | Output directory (defaults to the target hostname) |

## Output

```
<hostname>/
  .git/                    # Reconstructed .git directory
    HEAD
    config
    objects/
    refs/
    ...
  <source files>           # Working tree reconstructed from git objects
  GitSurfer-Report.txt     # Plain text report
```

### Report format

```
GitSurfer Report
================
Target  : https://example.com/.git/
Started : 2026-03-12 14:32:00
Ended   : 2026-03-12 14:33:23
Duration: 1m23.4s

[SUCCESS] 312 file(s) downloaded
[FAILED]  5 file(s)

Downloaded:
  - HEAD
  - config
  - objects/pack/pack-abc123.idx
  ...

Failures:
  - info/refs                          -> HTTP 404
  - objects/pack/pack-def456.pack      -> timeout after 4 attempt(s)
  ...
```

## How It Works

### `recon`

Probes a fixed list of known `.git` entry points (`HEAD`, `config`, `packed-refs`, `index`, `logs/HEAD`, ref directories, etc.) and reports which are accessible, returning HTTP status codes and sizes. No files are written to disk.

### `dump`

**Phase 1 — Enumeration**
If directory listing is active, GitSurfer recursively walks all linked paths to build a complete file list. Pack index files (`.idx`) are downloaded during this phase; large `.pack` files are deferred.

**Between phases**
Pack indexes are parsed to build the set of SHA1s already in pack files. Any metadata files downloaded in phase 1 (ref files, reflogs, etc.) are scanned for SHA1 hashes to seed the object graph.

**Phase 2 — Download**
Known git metadata paths are fetched (`HEAD`, `config`, `packed-refs`, `info/refs`, common branch refs, reflogs, etc.), pack files are downloaded, and the commit object graph is walked recursively: commits → trees → blobs. Objects already in pack files are never requested as loose objects.

**Reconstruction**
The working tree is rebuilt from the downloaded objects, writing all source files to the output directory.

### `missing`

Analyses an existing local dump to detect what is absent: pack files whose `.idx` was downloaded but `.pack` was not, and loose objects referenced in the commit graph that are not available locally. It then offers to re-download everything missing in two phases — packs first, then loose objects — so that objects covered by a recovered pack are never fetched individually.

### `rebuild`

Reconstructs the working tree from an existing local `.git` directory without making any network requests. Useful after a partial dump or after manually adding missing objects. In normal mode it shows a compact per-commit summary; in verbose mode (`-v`) it shows a per-directory breakdown with SHA and ok/failed counts.

## Dependencies

- [`github.com/enetx/surf`](https://github.com/enetx/surf) — HTTP client with Chrome TLS fingerprinting
- [`github.com/spf13/cobra`](https://github.com/spf13/cobra) — CLI framework

## Credits

Heavily inspired by git-dumper, kudo's to `artaud` for the amazing project
- [`github.com/arthaud/git-dumper`](https://github.com/arthaud/git-dumper)

## Disclaimer

This tool is intended for authorized penetration testing and security research only. Do not use it against systems you do not have explicit permission to test.
