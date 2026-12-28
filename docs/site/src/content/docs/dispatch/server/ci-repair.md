---
title: CI repair
---

Dispatch repairs CI copies that the broker no longer retains.
It uses a retained receipt to name each missed GitHub object, and publishes GitHub's answer on the CI lane for the intake to apply.

## What proves a loss

Before advancing its committed checkpoint, the intake compares the next sequence with the first retained sequence of `ENVOY_CI_COPIES`.
A lower checkpoint proves a lost prefix only in the same stream incarnation.
A lost sequence does not on its own name a CI object.

For a lost prefix, the intake stores a durable cursor before it advances its checkpoint.
Recovery waits for the receipt intake to catch up to the retained boundary.

A retained copy or a gap in numbering alone does not authorize a read.
A stream identity change or insufficient receipt coverage leaves the record unknown; older receipts cannot authorize recovery in a replacement stream.


## How it reads

Each delivery reconcile pass scans at most 128 candidate receipt rows and sends at most 100 GitHub requests, including credentials and redirects.
It sends object requests one at a time under the existing reconcile lease.
The durable cursor resumes unfinished work; it stays open for late receipts during the coverage window.

The repository's App authorizes the read.
Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; commit statuses by repository, commit and context.
A read claims the object's receipts before its object request goes out.
The claim covers the object's receipts at or before the copy stream's last sequence, so duplicate receipts do not repeat a read that may have reached GitHub.
An App credential request, the installation lookup or the token mint, runs before the claim, so one that fails or that the request cap refuses takes no claim.
An object request that never went out, refused by a recorded rate-limit hold, the request cap or the pass's deadline, releases its claim at once under the object's lock, so its receipts stay owed; where that release fails, the claim lapses like any other.
An object request that went out keeps its claim, and so does a redirect whose follow-up the request cap refuses, since its first request went out.

A claim has a lease of 30 minutes from the time its write ran (`claimed_at`, the database's `clock_timestamp()`).
Once the broker stores GitHub's answer, unless GitHub answered with a server error (5xx), the read ends the lease: `claimed_at` becomes `infinity`, and the claim stays while the receipt is kept.
Where that write fails, the claim keeps its lease, and once the lease lapses the pass looks for the stored answer as below.
So an object GitHub answered with 404 is not read again for the receipts the claim holds, and neither is one whose stored answer was a rate limit (403 or 429) or too large to keep.
An answer with a server error, or one that proves neither the read's boundary nor its object, keeps the lease.
Before its reads, each pass looks on the notification stream for the stored answer of each claim whose lease has lapsed, as far as its search time allows: a receipt repair answer of the object, with the claim's boundary and epoch, that is not a server error.
Where the stream holds it, as when the process stopped after the broker stored the answer, the pass ends the lease, and the object is not read again.
Where it holds none, as when the process stopped after the claim committed or GitHub's answer was lost, the pass releases the claim under the object's lock, moves back each cursor of a waiting or ready loss range that passed a released receipt, and gives that range the first turn, so the object can be read again in that pass.
A release, at once or after a lapse, also gives the loss scan back each owed receipt of the object at or before the claim's boundary that the scan checked, so the scan reads it again.
A loss range does not finish while one of its receipts holds a claim whose lease has not ended, checked or not, or is owed and unchecked, as when an overlapping pass released its claim, or the intake inserted it, after the range's last scan, so a claim whose answer was lost late in the range's coverage window is released into an open range once its lease lapses.
A lease ends only for its own boundary: a claim the release before this one took over an ended lease counts as not ended.
The search starts 5 minutes before the earliest time the claim's answer can have been stored (`answer_after`), or at the subject's first message where that time is unknown.
For a claim, a pass reads at most 1,000 messages for at most 10 seconds, and the next pass of the same process goes on from where it stopped, or starts again where the claim's start moved earlier; a pass starts no search once a quarter of the time it had left when its searches began has passed.
A claim an older release took has no time of its own, so the next pass gives it the pass's time and no `answer_after`, and it lapses like any other.
The claim lease migration gives each unanswered claim it finds the migration's time and no `answer_after`.
A receipt that arrives while its object's claim is released takes the object's lock and copies the claim from the object's other receipts, so it does not keep a released claim.
An answer through a boundary settles each receipt of its object at or before that boundary, whatever claim the receipt holds when the CI intake applies it.
A receipt that another intake inserts while its object's claim is taken or its answer applies can miss both, and hold the claim, or no claim, with no answer, which would leave its commit's CI evidence incomplete.
So each pass, before its reads, settles each receipt that holds a claim, or that the loss scan checked, where another receipt of the same object holds a claim at or after its own sequence and a repair answer through that claim's boundary, and marks owed the check states at the settled receipt's head, so the settler reads the head again.
The retention of applied deliveries keeps the receipt that holds such an answer until the pass has settled each receipt that answer missed.
A receipt whose own delivery applied is no answer for another receipt, and neither is a mark below its claim's boundary that a receipt copied when it was inserted.
The pass cannot tell such a mark from a repair answer where the mark equals the claim's boundary, and there takes it for an answer through the claim: a receipt whose own delivery applied while it holds a claim through its own sequence, or a receipt inserted late that copied its object's greatest mark, as before this release, where that mark is another receipt's own delivery.

The loss scan counts an unclaimed receipt as covered, and checks it, while another receipt of its object holds a claim at or after its sequence; that rule is older than the lease, and the lease keeps it.
The scan decides under the object's lock, so it does not check a receipt whose covering claim an overlapping pass released, or that such a pass claimed, after the scan read it.
A repair answer through that claim's boundary then settles the checked receipt, and a release of the claim gives the receipt back to the scan.
Where the claim's stored answer settles nothing, such as a rate limit or an answer too large to keep, the lease ends, the checked receipt stays unread, and its commit's CI evidence stays incomplete.
During a rolling deploy, while the release before this one still runs its receipt intake, a receipt it adds copies a claim's boundary without the claim's time or the object's lock, even where its own sequence is above the boundary, and this release gives it a lease of its own, so an earlier receipt released from the claim can be checked against it and is read again only once that lease lapses.

While the release before this one still runs passes during a rolling deploy, two more cases apply.
It finishes a loss range whose coverage window has ended whatever leases the range holds, so a claim in it whose answer was lost is released into a finished range, and its receipt is not read again.
It releases a claim it took by clearing the claim's boundary alone, so where it takes the same boundary again, the claim keeps the time this release gave the first one, can lapse early, and its object is read once more.

Denied, rate-limited or unusable answers leave the receipt unread.
The receipt of a copy on `ENVOY_CI_COPIES` is covered only by a matching answer or by its own delivery, applied by the CI intake; a full backfill does not cover it.

## Logs and metrics

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.

- A proven prefix with incomplete receipt coverage uses the existing `dispatch-ci-intake-gap` ERROR alarm, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch emits the alarm.

- `dispatch ci loss recovery: scan`: the proven range and the receipt rows scanned and processed in the pass.
  An empty scan is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer.
  After a request for a lost object may have reached GitHub, the repair asks again for the receipts the claim holds only once the claim's lease lapses with no stored answer, or with a stored server error.
  So after `dispatch ci loss recovery: receipt remains unread`, expect the object to be read again where the request was never sent, and after the lease lapses where GitHub's answer was lost, was a server error, or did not prove its object, except where the loss scan checked the receipt as above or its range is no longer waiting or ready.

- `dispatch ci loss recovery: released a lapsed claim`: the pass found no stored answer of a lapsed claim, other than a server error, and released those of its receipts that were still lapsed, if any, so they are owed again.

- `dispatch ci loss recovery: a lapsed claim's answer is stored, so the claim stays`: a lapsed claim's answer was found on the notification stream, so its lease ended.

- `dispatch ci loss recovery: a lapsed claim's answer is looked for again in the next pass`: the search reached its 1,000 messages, its 10 seconds or the end of the pass's search time before it found the answer or the end of the subject.

- `dispatch ci loss recovery: lapsed claims wait for the next pass`: the pass's search time ended with `claims` lapsed claims not yet searched.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake.
  Receipt recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.
