# Overview

Open `/` to review a selected set of issue trees, one project, all projects, or a set of experiments.
Use **Edit checkpoint** to set when the lists start.
The default is your last comment in the selected scope when the service has its record.
A comment does not show what you read.

## Since check-in

**Since check-in** comes first.
**Done** lists the pull requests merged after the checkpoint and the issues that reached done.
**Not merged** lists each open pull request of the selection with one record that holds it: a failing check on its current head, a requested change, a removal from the merge queue or a stopped automatic merge, or an open prerequisite of its issue.
A row shows the record's reason, source, time, age at the cutoff and link, all from that one record.
The Pull requests surface reads the pull request records.
The Overview adds the open prerequisite only when the pull request has no record of its own, and dates it from the first issue snapshot that holds the link.
A merge shows the issues it was credited to when it merged if Dispatch later moved the credit.

**Done** also lists each host whose agent records are not complete through the cutoff, with the time they were read through and the receipt's detail.
The block says once that the lists leave out work done on those hosts after those times, so an empty list there does not mean that nothing was done.
A host whose records stop after the checkpoint comes first; a host whose records stop before the checkpoint is listed apart.

Each number on the page states the time or the period it covers, and times read to the minute; a time's full value, to the second, is its title.
When a row's reason or status is not known, one sentence above the list says so and for how many of the rows shown, and the rows leave the label out.

The change list uses native event times.
It lists comments, asks that are no longer open, issue state changes, claims, document creations and approvals, pull request credit changes and deployments.
An ask that is still open, and each comment in its thread, waits in a Dispatch inbox, so the Overview does not repeat them.
The list leaves out acceptance check states, comment deliveries and document versions.
Comments and documents are kept for the read model's retained window.
Issue states, asks, credit and deployments are kept for all recorded time.
The list separates new records from older summaries.
A decision request quoted from a comment is not an open Dispatch ask.

An experiment selection has sessions but no issue or pull request records, so these lists say so instead of showing zero.

## What each figure claims

Each figure takes its claim from the state of its sources at the request.
The check-in data and the work data are the Overview's own data, and one refresh prepares both.
A source that is not current never makes a figure complete.
An unknown figure shows "Unknown" and the reason, with no number, no time and no empty-list text.
A partial figure shows its value with the gap beside it.
A complete figure shows its value alone.
Each block states once the time its lists are read through.
A later page of a list keeps the claim its response gave: when that claim is not complete and differs from the first page's, its state and reason follow the rows it brought.
A source "still loading" has data complete only from a UTC day, while a first fill loads earlier days; it can also be older at the same time, and the figure then names both gaps.
A figure counts the loading as a gap only when it reads records from before that day.
The open pull requests, the open work and the states at the cut read every earlier record, so any loading day is a gap for them.
The check-in lists read from the earlier of the window start and the checkpoint.

| Figure | Unknown when | Partial when |
|---|---|---|
| Issue count | Never | The Overview's own data is not current, so an issue created after the cut can be counted |
| Session count | The session periods are not from this generation | The agent records of a host of the selection's sessions are not complete through the cutoff |
| Hosts that can hide work | The session periods are not from this generation | A host's agent records are not complete through the cutoff: each such host shows its read time and the receipt's detail |
| Merged pull requests | The pull request data is missing | The pull request data is older or still loading; the credit at merge shows only when the check-in data is current |
| Issues done | The check-in data is missing | The check-in data is older or still loading, or the checkpoint is before the start of the kept comments |
| The read-through line of each block | Every source of the block is missing; the reason also says when the latest refresh failed | A source of the block is not current: the line keeps the time of the current sources and names each other source with its gap. Also when the latest refresh failed |
| Not merged and its holds | The pull request data is missing | The pull request data is older or still loading, or the work data is not current. A pull request keeps its own hold record; for the rows with none, one sentence above the list says that their reason is not known. "No recorded reason" shows only when every search was ready |
| Changes, decisions in comments and earlier summaries | The check-in data is missing | The check-in data is older or still loading, or the checkpoint is before the start of the kept comments |
| Checkpoint | The check-in data is missing: the comment history is not ready, and you can still set a checkpoint | The checkpoint is before the start of the kept comments |
| Open-work counts and list | The work data is missing | The work data is older or still loading |
| Completion series | The work data is missing | The work data is older or still loading; it counts the same issues as the header and the open-work counts |
| Forecast | The work data is missing, so no date shows | The work data is older: its time stands beside the forecast |
| Any check-in or open-work figure of an experiment selection | Always: "Experiments have no issue records", never zero | Never |

## Open work

Open work lists the open issues of the selection with their recorded prerequisites at the same cutoff.
It reads the same issues as the page header.
An issue's state at the cut has two sources.
The first is its latest Dispatch record at or before the cut, received by the observation time.
The second, for an issue with no such record, is its issue life in the store: its status, assignee and prerequisites are the last value of each of the life's histories at or before the cut, never the life's current value, and its title is the life's.
An issue that has Dispatch records takes nothing from its life, so at a cut before its first record it has no state.
A life has no receipt time, so each of its changes counts as received at its event time.
An issue with no state at the cut is unknown: the header, the open-work counts and the completion series count it, but the open-work list does not show it.
An issue whose creation record is after the cut, received by the observation time, is left out of every figure.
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
The check-in's `observedAt` is the receipt cutoff of its Dispatch records, which is earlier while those records are behind; `pullsObservedAt` is the cutoff at which the pull requests and their holds were read, and a hold's age runs to it.
Read each response's `claims`, keyed by figure in the shared coverage shape, before you read a figure or an empty section: a figure whose claim is unknown is null or empty.
Read later pages from `/api/overview/checkin/page` and `/api/overview/work/page` with a section's `next` cursor and the same selection and cutoff.
A cursor from another generation answers 409 `stale_generation`; one from another selection answers 400 `invalid_cursor`.
The OpenAPI document at `/api/openapi.json` describes these routes.
