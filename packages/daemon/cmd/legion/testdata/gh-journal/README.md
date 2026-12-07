# gh-journal fixtures

The fixtures of `gh_journal_test.go`, the tests of `legion gh-journal` and of the journal hook in the `legion gh` relay.
They were captured on 2026-12-07 with gh 2.98.0 and curl 8.14.1.
No file holds a token, a cookie or a body.

## FX5: `fx5-repos-cybermonklabs-legion-200.txt`

Captured with the real gh, through a pod's `gh`, which runs `legion gh`:

```sh
gh api -i repos/cybermonklabs/legion > fx5-raw.txt
```

Only the status line and the response header lines the journal and the tests read were kept:

```sh
awk '/^\r?$/ {exit} {print}' fx5-raw.txt | grep -a -i -E '^(HTTP/|Etag:|X-Github-Request-Id:|X-Ratelimit-(Limit|Remaining|Reset|Resource|Used):)'
```

gh prints its status line with a bare line feed and each header with a carriage return and a line feed, and the file keeps both as gh printed them.
`gh api -i` prints no request header, so gh's Authorization header is in no capture, and the answer's body was dropped.
The status line is `HTTP/1.1` because gh reads the answer from the relay's Unix socket, which speaks HTTP/1.1.

## `fx5-repos-cybermonklabs-legion-304.txt`

The same read, revalidated with the 200's ETag, which GitHub answered 304 and gh reported with exit 1 (`gh: HTTP 304`):

```sh
gh api -i -H 'If-None-Match: <the Etag of fx5-raw.txt>' repos/cybermonklabs/legion > fx5-304-raw.txt
```

It was cut to the same lines with the same command.

## `curl-pulls-0-404.headers`

curl's own header file (`-D`) of an answer that is not 2xx, from an unauthenticated read, so the request carried no credential:

```sh
curl -q -sS -D curl-404.headers -o /dev/null -H 'Accept: application/vnd.github+json' https://api.github.com/repos/cybermonklabs/legion/pulls/0
```

Only the status line, `x-github-request-id` and the `x-ratelimit-*` lines were kept, with the empty line that ends curl's header block:

```sh
{ grep -a -i -E '^(HTTP/|Etag:|X-Github-Request-Id:|X-Ratelimit-(Limit|Remaining|Reset|Resource|Used):)' curl-404.headers; printf '\r\n'; }
```

The test's stand-in curl copies this file to the path its `-D` names, as curl writes it there.

## The oracle: `oracle-journal.jsonl` and `oracle-canonical.json`

`oracle-journal.jsonl` is a fixed journal of the unit `jr7-oracle`, in the record schema `docs/deployment.md` names, written once for this test with a short Python script, not by the recorder.
It holds the registration of a reconcile's unit of one pull request (its `subject` and `reconcile_unit` set, its session in Cyrillic letters), ten numbered requests and their answers, routes whose query keys join with `&`, the fourth request's start lost with its `collection_error` in its place, the tenth request unanswered, and the second response written twice, the second time with its keys in another order and spaces between them.
The test gives the unit `seq` 10, so its close counts ten requests, nine responses and the fourth start unacknowledged.

`oracle-canonical.json` and the digest are computed by Python's own `json` and `hashlib`, which share no code with the recorder:

```sh
python3 -c 'import hashlib, json, sys
rows = {}
for line in open(sys.argv[1], encoding="utf-8"):
    if line.strip():
        row = json.loads(line)
        rows.setdefault(row["observation_id"], row)
array = [rows[k] for k in sorted(rows, key=lambda k: k.encode("utf-8"))]
data = json.dumps(array, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode("utf-8")
open(sys.argv[2], "wb").write(data)
print(len(array), len(data), hashlib.sha256(data).hexdigest())' oracle-journal.jsonl oracle-canonical.json
```

It printed, with Python 3.13.5:

```text
20 12181 67dbfa88829f7111d40fb5d88b58d1dd4109e329483600523b2fd370e076bd7e
```

The script keeps the first record of each `observation_id`, orders the records by the ID's UTF-8 bytes and writes RFC 8785's form of an array of objects of strings, nulls and nested objects: `sort_keys` orders keys by code point, which for these ASCII keys is RFC 8785's UTF-16 order, and `ensure_ascii=False` writes every character but the escaped ones as it is.
`ghJournalOracleDigest` in the test is that digest, and the test holds the recorder's array to `oracle-canonical.json` byte for byte.
A change of either file changes the other and the digest, so run the command again after one.
