# The lines the scanner is held to

Each file beside this one is one line of Dispatch's access log, captured from production on
2026-12-03 with the `gcloud logging read` command written beside it below, and then cut for this
public repository before the file was written; one file, `edit-slug-route-no-path.txt`, is
another file's line cut further, as named below. `TestAgentEditShareReadsTheAccessLogLines` reads
them, so the scanner is held to the lines a pod writes rather than to lines this repository made
up.

## The cut

Every captured line was cut this way, before any file here was written:

- the values of `caller`, `credential`, `host`, `address`, `peer` and `user_agent` are
  placeholders, each holding the word `placeholder`, with the field's own name and the quoting
  the captured value had: a bare value stays bare, a quoted one stays quoted, and the one
  captured `caller=""` stays the quoted empty value it was. The scanner reads none of these
  fields, which is what the test holds it to: no field it keeps may hold the word `placeholder`;
- every id in a `path` is a fixed one: the document id `00000000-0000-4000-8000-000000000000`,
  the issue key `ISSUE-1` and the document slug `a-document`;
- the line of another message (`other-message.txt`) keeps its `time`, `level` and `msg` and
  nothing else, since such a line can carry anything;
- the field order, the quoting, and the value of every other field - `time`, `level`, `msg`,
  `method`, `route`, `status`, `elapsed_ms`, `caller_kind`, `bytes`, `db_ms`, `db_calls`,
  `db_wait_ms`, `roster_wait_ms` - are the captured line's own.

A line the test cuts in the middle of a quoted value is made in the test from one of these
fixtures, not stored here.

`edit-slug-route-no-path.txt` is `edit-slug-route-200.txt` with its `path` field taken out and
every other byte kept, which is the shape a slug route's line takes in the file the measurement
reads in production: that file's cut keeps a path only on a line of the two id routes, whose path
names a document by its id, so it names no issue key and no document slug.

## The captures

`edit-id-route-200.txt`, the first line of this capture, whose filter selects the `POST` lines of
every edit route:

```
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"msg=\"dispatch: request\" method=POST route=" AND textPayload:"/edits path=" AND timestamp>="2026-11-30T04:59:00Z" AND timestamp<"2026-11-30T05:00:00Z"' --project=<gcp-project> --limit=5 --format='value(textPayload)'
```

`edit-slug-route-200.txt`, the issue slug route, whose window held one line:

```
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"msg=\"dispatch: request\" method=POST route=/api/v1/issues/{key}/artifacts/{slug}/edits" AND timestamp>="2026-11-30T04:00:00Z" AND timestamp<"2026-12-01T04:00:00Z"' --project=<gcp-project> --limit=2 --format='value(textPayload)'
```

`edit-not-200.txt`, an edit line whose status is not 200, the third line of this capture, which
is also a line of a caller kind that is not `session`, with a quoted empty `caller` and no
`credential` field at all:

```
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"msg=\"dispatch: request\" method=POST route=" AND textPayload:"/edits path=" AND NOT textPayload:"status=200" AND timestamp>="2026-11-30T04:00:00Z" AND timestamp<"2026-12-01T04:00:00Z"' --project=<gcp-project> --limit=3 --format='value(textPayload)'
```

`edit-quoted-user-agent.txt`, an edit line whose `user_agent` the log quoted, whose placeholder
holds the spaces and the escaped quote a quoted value can carry:

```
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"msg=\"dispatch: request\" method=POST route=" AND textPayload:"/edits path=" AND textPayload:"status=200" AND textPayload:"user_agent=\"dispatch/" AND timestamp>="2026-11-30T04:00:00Z" AND timestamp<"2026-12-01T04:00:00Z"' --project=<gcp-project> --limit=1 --format='value(textPayload)'
```

`other-route-post.txt`, a `POST` of a route that is no edit route:

```
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"msg=\"dispatch: request\" method=POST route=/api/v1/issues/{key}/comments" AND timestamp>="2026-11-30T04:00:00Z" AND timestamp<"2026-12-01T04:00:00Z"' --project=<gcp-project> --limit=2 --format='value(textPayload)'
```

`write-put.txt`, a write that is no edit, which the measurement keeps only the `elapsed_ms` of,
and which the filter above selects none of, since that one selects `POST` lines:

```
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND (textPayload:"msg=\"dispatch: request\" method=PUT route=" OR textPayload:"msg=\"dispatch: request\" method=DELETE route=") AND timestamp>="2026-11-30T04:00:00Z" AND timestamp<"2026-11-30T05:00:00Z"' --project=<gcp-project> --limit=1 --format='value(textPayload)'
```

`other-message.txt`, a line of another message, which the filter above selects none of either:

```
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND NOT textPayload:"msg=\"dispatch: request\"" AND timestamp>="2026-11-30T04:59:00Z" AND timestamp<"2026-11-30T05:00:00Z"' --project=<gcp-project> --limit=1 --format='value(textPayload)'
```
