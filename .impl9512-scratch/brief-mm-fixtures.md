# Brief: block mm-fixtures (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first (but see the workspace override below), then your block `blocks/mm-fixtures.md` (plan v54), the root `AGENTS.md` ("Conventions": the repository is public; no private infrastructure name in any file), `packages/envoy/infra/AGENTS.md`, `skill://agent-secrets`, and INFRA-9901's captures and their source files in `packages/envoy/infra/fanoutcmd/testdata/captured/` (the GKE cluster answer and the three Kubernetes Deployment answers): they are the form to follow, and this block reuses them as they are.

## Workspace override
You work in the auxiliary jj workspace `/legion/scratch/tmp/impl9512/ws-aux`, not the main one (two other workers write the main one). Every path is relative to it. No commits, no jj or git writes.

## Goal
Capture, scrub and commit (to the tree, uncommitted: your caller commits) one real answer of each outside system the turn-on read parses that INFRA-9901 did not capture:
1. Cloud Monitoring's alert policies list (`projects.alertPolicies.list`), for one policy;
2. Cloud Monitoring's notification channels list (`projects.notificationChannels.list`), for one channel;
3. one Managed Prometheus query answer (the Prometheus HTTP API `api/v1/query` that Cloud Monitoring serves for a project).
Each goes under `packages/envoy/infra/fanoutcmd/testdata/captured/` with a `<file>.source.md` beside it in the form INFRA-9901's source files use: the source, the method, the committed file's SHA-256 and each rewrite, never the raw answer's hash.

Try the staging project first, as the block says, with the identities a session can use (this pod's Workload Identity principal through `gcloud auth print-access-token`, and a builds Job through `"$LEGION_REMOTE_TEST" --sh '<command>'` at a pushed ref, which your caller can name if you need it). Where no identity reaches staging, do as INFRA-9901 did: record each refused call and its answer in the source file as the missing grant, and capture from a project the identity does reach, saying so. Where no identity reaches a source at all, build that reader's stand-in answer from the API's published reference and say so in its source file.

Scrub every identifying value to a placeholder of the same form before any file lands in the tree, whether or not a reader parses it: every project, project number, policy and channel name and id, display name, email (`mutatedBy`, `creationRecord` among them), label, user label, notification channel address, metric label value, IP address, URL and documentation text that names private infrastructure. Keep each field and its form. Never write a raw answer inside the workspace: keep raw answers under `mktemp -d` in `$TMPDIR` and delete them when done. Run `legion leak-check text fixture` on each committed file and its source file, and report its output.

Writable paths: new files in `packages/envoy/infra/fanoutcmd/testdata/captured/` only.

Report path: `/legion/scratch/tmp/impl9512/report-mm-fixtures.md` (keep it current): each capture, the identity and call used, each refused call with its answer, the leak-check output, and each file's SHA-256.
