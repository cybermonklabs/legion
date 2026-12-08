# Captured fixtures of the evidence readers

Each file here is another system's output, captured from the real system on 2026-12-07 and scrubbed before it was committed.
The tests that read them are in `judge_evidence_log_test.go`.
`TestTheProjectorReadsTheCapturedLogEntries` and `TestTheProjectorReadsTheCapturedListing` in `judge_evidence_test.go` also exercise these captured shapes through the projector.

## `calls.json`

The broker's log entries as `gcloud logging read --format=json` writes them, the form the `--calls` file of `envoy-broker audit-evidence project` holds:

```sh
gcloud logging read 'resource.type="k8s_container" AND resource.labels.container_name="envoy-broker"' \
  --project=<project> --format=json --limit=3 --freshness=2h > calls.json
```

It holds three entries of the broker's container: one airlock call line, of a grant no judge decided and so with no `judge_evidence`, and two edge request lines.
The broker's line is the entry's `jsonPayload`, its text in `jsonPayload.message`, not `msg`.
The entry's time is `timestamp`, outside the payload; the payload's own `time` is the handler's.

## `listing-captured.txt`

A flat listing as `gcloud storage ls` writes it: one `gs://` object URL a line, with no header and no blank line.

```sh
gcloud storage ls gs://<bucket>/<object-1> gs://<bucket>/<object-2> gs://<bucket>/<object-3> > listing-captured.txt
```

The three objects are not objects of an audit archive: the file holds the syntax of a listing's line, which `ParseListingLine` reads, and nothing of an archive's keys.
The archive's own listing, `listing.txt`, is the same flat form, `gcloud storage ls 'gs://<bucket>/audit/v1/**'`; a `--recursive` listing adds a header line and a blank line for each prefix, so it is not that form.

## How each file was scrubbed

Every member name, value type and nesting is kept, and so are the order and the indentation `gcloud` writes (`json.dumps` with sorted keys and an indent of 2).

- Ids become fixed values: each `insertId` `000000000000000N`, the answer id `00000000000000000000000000000001`, and each UUID `00000000-0000-4000-8000-00000000000N`.

- Issue keys become `ACME-<n>`, and the secret's name `ACME_GITHUB_READ`.

- The project, the cluster, the namespace, the node, the pod and its template hash, the region and the zone become `example-*` values, `0000000000` and `aaaaa`.

- The bucket becomes `example-bucket`, and each object's name neutral words.

- Kept as captured: protocol constants (the methods, the paths of public APIs, the statuses, the protocol, the user agent of Google's health check, the severity and the resource type), the broker's own messages and container name, and the times.

The shapes were then compared with the raw captures, member for member and type for type, and the raw captures were deleted.

## Projector fixtures

`judge_evidence_world_test.go` builds verified-index inputs from the evidence types, without a database or a network client.
Each test changes a copy of the inputs to check one finding, missing-evidence rule, window boundary or refusal.
The window tests use cursor order independently of row timestamps and include older grants selected only as anchors.
The call tests include a GitHub target with two repositories and use `TargetResources.Holds` to check membership.

The classification fixture in `judge_evidence_test.go` is authored test data, not a production capture.
It has four top-level members: `version`, `revisions`, `scopes` and `sources`.
`revisions` is an array of the nine-member objects that `policy-head` prints.
`scopes` and `sources` are arrays whose entries identify a policy `name`.
Each scope lists `fingerprints`, `allow` rows and `permissions`; a scope with an empty fingerprint also lists `value_versions`.
Each source lists `reserved` operations.
A scope holds each allow row's `method`, `host` and `pathPrefix` once; a repeated tuple refuses the file, since it would give one call two classes.
An allow row's `method`, `host` and `pathPrefix` have no length bound, in the classification and in a call record: the profile states them, and no reader of the profiles file bounds them.
The tests hold a 300-byte prefix and a 512-byte uppercase name to that.
The projector reports the SHA-256 of the classification's exact bytes.

`ProjectEvidence` accepts verified index boundaries and rows through `EvidenceArchive`, the calls reader, classification bytes and explicit window durations.
The command supplies the 24-hour lookback and five-minute padding defaults.
Only `ArchiveIndex.Start` is needed for a failed index; `Failed` records the failed object's key and kind.
An archive reader's form error belongs in `Refused`, and a listing form error in `EvidenceArchive.Listing`.
A request.granted row whose `judge_evidence` names another `grant_id` or `request_id` than the row's own is refused, exit 3, so no call joins it.
Usage errors exit 4 before reading inputs.
An input outside its form exits 3; otherwise findings exit 1 before missing evidence exits 2, and a complete report with no finding exits 0.
The report includes `exit_rule` to state this precedence.
