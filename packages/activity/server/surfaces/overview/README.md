# Overview

Open `/` to review a selected set of issue trees, one project, all projects, or a set of experiments.
Use **Edit checkpoint** to set when the lists start.
The default is your last comment in the selected scope when the service has its record.
A comment does not show what you read.

## Since check-in

**Since check-in** comes first.
**Done** lists the pull requests merged after the checkpoint and the issues that reached done.
**Not merged** lists each open pull request of the selection with one record that holds it: a failing check on its current head, a requested change, a removal from the merge queue or a stopped automatic merge, or an open prerequisite of its issue.
A row with none of these says "No recorded reason".
A row shows the record's reason, source, time, age at the cutoff and link, all from that one record.
The Pull requests surface reads the pull request records.
The Overview adds the open prerequisite only when the pull request has no record of its own, and dates it from the first issue snapshot that holds the link.
A merge shows the issues it was credited to when it merged if Dispatch later moved the credit.

**Done** also lists each host whose agent records stop before the cutoff, with the time they were read through.
Work on that host after that time is not shown yet, so an empty list there does not mean that nothing was done.
Before the first pull request refresh, the pull request counts show as not ready instead of zero.

The change list uses native event times.
It lists comments, asks that are no longer open, issue state changes, claims, document creations and approvals, pull request credit changes and deployments.
An ask that is still open, and each comment in its thread, waits in a Dispatch inbox, so the Overview does not repeat them.
The list leaves out acceptance check states, comment deliveries and document versions.
Comments and documents are kept for the read model's retained window.
Issue states, asks, credit and deployments are kept for all recorded time.
The list separates new records from older summaries.
A decision request quoted from a comment is not an open Dispatch ask.

An experiment selection has sessions but no issue or pull request records, so these lists say so instead of showing zero.

## Open work

Open work lists the open issues of the selection with their recorded prerequisites at the same cutoff.
It reads the same issues as the page header.
A prerequisite chain alone does not establish a finish date.
Dispatch closure is not delivery.

A date shows only when a held-out test of the forecast method passes.
The test takes the issues first seen open in the 14 days before the cut, and counts one only when its range ended before the cut.
An issue that finished inside its range counts as covered; one that finished outside it, or is still open, counts as a miss.
The test needs at least 20 finished issues, and at least 70% of the counted issues covered.
Otherwise the card says "No reliable date" and gives the reason.

## Read with an agent

Read `/api/overview` with the same scope and window parameters as Timeline for the first page of open work and the selection's sessions.
Then read `/api/overview/checkin` with the same selection, the response's `receipt.generation` as `generation`, and the resolved `from` and `to`.
On that route, `since` sets an explicit checkpoint.
On both routes, `observedAt` sets the latest eligible receipt time.
Both accept UTC timestamps.
The event cutoff comes from the selected window.
Read each response's coverage before interpreting an empty section.
Read later pages from `/api/overview/checkin/page` and `/api/overview/work/page` with a section's `next` cursor and the same selection and cutoff.
A cursor from another generation answers 409 `stale_generation`; one from another selection answers 400 `invalid_cursor`.
The OpenAPI document at `/api/openapi.json` describes these routes.
