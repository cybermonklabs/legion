---
title: Results history fill
---

`envoy-dispatch results-fill` stores, for each issue a results read answers for, every fact its answer rests on, once.
Both results routes (`GET /api/v1/issues/{key}/results` and `GET /api/v2/issues/{key}/checks`) answer from the store, so an issue whose facts no writer has stored yet answers `not_recorded` until a writer stores them.
The writers that keep the store current are the GitHub intake, the result record route and the delivery reconcile.
This command is the one that covers the history those writers never saw.

Run it once, after the release that brings the stored-fact results read has deployed to every serving replica.
The server never runs it: run it as a Kubernetes Job, as [CI backfill](/legion/dispatch/server/ci-backfill/) says of its own, on the deployed image and with the settings the app's container sets.

## What it reads

The run walks two phases, each in issue-key order:

1. the issues a reader asks for now: every open issue, and every issue that holds an explicit link;

2. the issues closed in the last 30 days that hold a merged pull request.

An issue closed longer ago is left out: a reader that asks for one gets `not_recorded`, and the delivery reconcile stores what that read leaves unread.

For each issue the run settles the facts the store-only results reader reports missing, reads the missing ones from GitHub, and asks again, so a fact an answer exposes is read in a later round.
It takes no cap of reads an issue: the share paces it.

## How it paces itself

Every send the run makes takes a permit of the `results_repair` share, which admits 240 GitHub REST sends an hour across every process.
The delivery reconcile's re-read of unread facts draws on the same share and comes first: while that step runs it holds the share's priority, and the fill's sends are refused until it ends.

A refused permit is not a failed read.
The run writes nothing for the fact it could not send, prints `paused until <time>`, waits until the share frees a send, and settles the same issue again.
The facts it already stored are no longer missing, so it resumes where it stopped.

`--hours HH-HH` holds the run to those UTC hours of each day, as [CI backfill](/legion/dispatch/server/ci-backfill/)'s flag of the same name does.
Outside the window the run waits and prints the time it waits until.

## What it prints

One line per issue:

- `<ISSUE> complete, <n> facts read` — the store now lacks no fact the issue's answer rests on;

- `<ISSUE> incomplete, <n> facts read, <m> unread` — a read failed, or the settle used up its rounds.
  The unread rows are the delivery reconcile's to read again; the issue is not counted complete.

- `<ISSUE> paused until <time>` — the share refused a send.

A last line counts the run: the issues complete and incomplete, the facts read, the facts GitHub refused, the pauses, the facts left unread by kind and reason, and the sends by installation.

## Resuming and starting again

The run keeps one cursor row, which names the phase and the issue it is settling.
A run stopped partway leaves the cursor there, and the next run starts at that issue: the facts the stopped run stored are no longer missing, so the issue costs only what it still lacks.

`--restart` starts again at the first issue of the first phase.

One run goes at a time: a second run refuses to start while another holds `results-fill`, and exits 1.
