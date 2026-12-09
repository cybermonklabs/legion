// The decisions of the pull request's events that INFRA-6266 states (spec v11 R3, and INFRA-3498
// v25, INFRA-5221 v4, INFRA-3111 v16, INFRA-3877 v13 and the case of INFRA-6661), in four lanes
// that share no state: the fold (classify's fold, a head's pushes, synchronizes, settlements,
// reopens and merge-state reads, followHead's window, p5c's kept settlement and wake), the review
// (the round, the reviewer's completion and its read of GitHub, the pass, merges and merge-state
// reads in the phases a conflict acts in), the design gate (INFRA-3111) and admission (INFRA-3877,
// the retire of a closable tree). No event of one lane reads or writes another lane's state, so a
// search of each lane alone reaches every state of that lane an interleaved run reaches.
// Each decision says what the code does with one input; the monitors below read the state before
// an event, the event and the state after it, and are written apart from the decisions.
module prfold_protocol {
  const MOVE_BOUND: int
  const WAIT_BOUND: int
  const STEP_BOUND: int
  const SETTLED_BOUND: int
  const HORIZON: int
  import prfold_fold(MOVES = MOVE_BOUND, WAITING = WAIT_BOUND, RUN_STEPS = STEP_BOUND, SETTLED = SETTLED_BOUND).* from "./fold"

  type Ev = { k: str, i: int }
  pure def ev(k: str, i: int): Ev = { k: k, i: i }
  pure def cap(n: int, bound: int): int = if (n > bound) bound else n

  // ---------------------------------------------------------------------------------------------
  // The fold lane.
  // ---------------------------------------------------------------------------------------------
  type Sync = { head: str, before: str, sender: str, at: int }
  type MergeRead = { head: str, mergeable: str, state: str, at: int, requested: int, checks: str }
  type Follow = { active: bool, head: str, at: int, seenHead: str, seenAt: int, pushed: bool, dropped: bool }
  type FoldLane = { pr: PR, log: List[Ev], released: bool, wakes: int, follow: Follow }
  pure def ran(name: str, id: int): Run = { name: name, id: id, head: "", conclusion: "", word: "" }
  pure def skipped(name: str, id: int): Run = { name: name, id: id, head: "", conclusion: "skipped", word: "skipped" }
  // Eighteen heads make the production 16-head memory and 16 waiting pairs overflow; the forward
  // and backward walks make 34 distinct moves, overflowing the production 32-move history.
  pure val HEADS = ["h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9",
    "h10", "h11", "h12", "h13", "h14", "h15", "h16", "h17", "h18"]
  pure val PUSHES: List[Push] = [
    { before: "h1", sha: "h2", app: false, sender: "a" },
    { before: "h2", sha: "h3", app: false, sender: "a" },
    { before: "h1", sha: "h2", app: false, sender: "b" },
    { before: "h2", sha: "", app: false, sender: "a" } ].concat(
      HEADS.foldl([], (acc, h) => acc.append({ before: "unlinked", sha: h, app: false, sender: "" })))
      .concat([
        { before: "h1", sha: "h2", app: true, sender: "a" },
        { before: "h1", sha: NO_COMMIT, app: false, sender: "a" },
        { before: "h1", sha: "h2", app: false, sender: "" },
        { before: "h2", sha: "h1", app: true, sender: "a" },
        { before: "h2", sha: "h4", app: true, sender: "a" } ])
  pure val SYNCS: List[Sync] = [
    { head: "h2", before: "", sender: "", at: 0 },
    { head: "h2", before: "h1", sender: "a", at: 2 },
    { head: "h3", before: "h2", sender: "a", at: 3 },
    { head: "h3", before: "h2", sender: "", at: 3 },
    { head: "h1", before: "h2", sender: "a", at: 4 } ].concat(
      range(1, HEADS.length()).foldl([], (acc, i) => acc.append({ head: HEADS[i], before: HEADS[i - 1], sender: "", at: 10 + i })))
      .concat(range(0, HEADS.length() - 1).foldl([], (acc, i) => acc.append(
        { head: HEADS[HEADS.length() - 2 - i], before: HEADS[HEADS.length() - 1 - i], sender: "", at: 40 + i })))
      .concat(range(0, 36).foldl([], (acc, i) => acc.append(
        { head: HEADS[i % 18], before: "unlinked", sender: if (i < 18) "a" else "b", at: 2 })))
      .append({ head: "h3", before: "h2", sender: "a", at: 2 })
      .concat([
        { head: "h2", before: "h1", sender: "a", at: 1 },
        { head: "h4", before: "h2", sender: "a", at: 4 },
        { head: "h1", before: "h2", sender: "a", at: 2 },
        { head: "h2", before: "h1", sender: "b", at: 2 } ])
  // c5 and c3 are INFRA-6661's two settlements of h2: A's run at generation 5, then a renumbered
  // record's A and B at generation 3. r6 re-runs A red; s1 is h1's; st names a newer commit status
  // of c5's numbering; t3 is h3's.
  pure val SETTLES: List[Settlement] = [
    { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 1)], generation: 5, snapshot: "c5" },
    { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 1), ran("B", 1)], generation: 3, snapshot: "c3" },
    { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 2)], generation: 6, snapshot: "r6", failing: ["A"] },
    { ...NO_SETTLEMENT, head: "h1", runsSet: true, runs: [ran("A", 1)], generation: 1, snapshot: "s1" },
    { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 1)], generation: 5, snapshot: "c5",
      statuses: [{ context: "S", state: "failure", createdAt: 2, head: "" }] },
    { ...NO_SETTLEMENT, head: "h3", runsSet: true, runs: [ran("A", 1)], generation: 1, snapshot: "t3" } ].concat(
      HEADS.foldl([], (acc, h) => acc.append({ ...NO_SETTLEMENT, head: h, runsSet: true, runs: [ran("A", 1)],
        generation: 1, snapshot: h })))
      .concat([
        { ...NO_SETTLEMENT, head: "h2", runsSet: true },
        { ...NO_SETTLEMENT, head: "h2", snapshot: "nil" },
        { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 1), ran("B", 2)], generation: 9, snapshot: "mixed-base" },
        { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 2), ran("B", 1)], generation: 1, snapshot: "mixed", failing: ["B"] },
        { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 2), ran("B", 3)], generation: 2, snapshot: "cancel", cancelled: ["B"] },
        { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 1)], snapshot: "status",
          statuses: [{ context: "S", state: "failure", createdAt: 3, head: "" }] },
        { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 1)], snapshot: "equal-second",
          statuses: [{ context: "S", state: "success", createdAt: 3, head: "" }] },
        { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 2), ran("B", 3)], generation: 3, snapshot: "fresh",
          statuses: [{ context: "S", state: "success", createdAt: 3, head: "" }] } ])
  pure val REOPENS: List[str] = ["", "h2"]
  pure val READS: List[MergeRead] = [
    { head: "h2", mergeable: "MERGEABLE", state: "clean", at: 5, requested: 0, checks: "concluded" },
    { head: "h2", mergeable: "MERGEABLE", state: "blocked", at: 4, requested: 0, checks: "concluded" },
    { head: "h1", mergeable: "MERGEABLE", state: "clean", at: 3, requested: 0, checks: "concluded" },
    { head: "h2", mergeable: "UNKNOWN", state: "unknown", at: 0, requested: -1, checks: "" } ]
  pure val FOLLOWS: List[{ head: str, at: int }] = [{ head: "h2", at: 2 }, { head: "h3", at: 3 }]
  pure val NO_FOLLOW: Follow = { active: false, head: "", at: 0, seenHead: "", seenAt: 0, pushed: false, dropped: false }
  pure val FOLD0: FoldLane = { pr: emptyPR("h1", 1), log: [], released: true, wakes: 0, follow: NO_FOLLOW }
  pure def runOpen(pr: PR): bool = isOpen(pr.hrun)
  pure def namedMoveRefusals(pr: PR): bool = {
    val n = { before: "h1", sha: "h2", sender: "a", at: 2 }
    val waiting = AdvancePullRequestHead(pr, { before: "h2", sender: "a", at: 4, since: 0 }, "h3")
    val named = NameMove(waiting, n)
    NameMove(pr, n) == pr and not(MovesBy(pr, "")) and not(MovesBy(pr, pr.head))
      and [{ ...n, before: "" }, { ...n, sha: "" }, { ...n, sender: "" }, { ...n, sha: "h1" }, { ...n, at: 5 }]
        .foldl(true, (ok, x) => ok and NameMove(waiting, x) == waiting)
      and NameMove(named, n) == named
  }
  pure def namesCount(pr: PR): int = runOf(pr.hrun).names.length()
  pure def repeatCount(pr: PR): int = pr.moves.foldl(0, (n, m) => if (m.repeats.length() > n) m.repeats.length() else n)

  // workflow's pullRequestSynchronized over the fold: a synchronize older than the newest applied
  // only names its move (NameMove); one that moves the head advances it; GitHub's clock rises.
  pure def applySync(pr: PR, x: Sync): PR = {
    val named = { before: x.before, sha: x.head, sender: x.sender, at: x.at }
    if (LateLifecycle(x.at, pr.headUpdatedAt)) NameMove(pr, named)
    else {
      val moved = if (MovesBy(pr, x.head)) AdvancePullRequestHead(pr, { before: x.before, sender: x.sender, at: x.at, since: 0 }, x.head)
        else NameMove(pr, named)
      { ...moved, headUpdatedAt: LatestClock(moved.headUpdatedAt, x.at) }
    }
  }
  pure def followSync(i: int): Sync = { head: FOLLOWS[i].head, before: "", sender: "", at: FOLLOWS[i].at }
  // The push GitHub's activity shows for a followed head (daemon's lostPushes): the catalogue's
  // push from the head the read saw to the head GitHub shows; -1 when none.
  pure def activityPush(from: str, target: str): int =
    range(0, PUSHES.length()).foldl(-1, (acc, i) => if (acc < 0 and PUSHES[i].before == from and PUSHES[i].sha == target) i else acc)
  pure def HeadPushKnown(pr: PR, target: str): bool = pr.pushes.foldl(false, (b, p) => b or p.sha == target)
  // workflow's mergeability for the evidence half: a read of another head, or older than the read
  // the record holds, is dropped; a zero-time read keeps the recorded time; a null `mergeable` counts
  // on from a run the record's last read wrote. p5c (INFRA-5221 R5) keeps the head it was read at.
  pure def applyRead(pr: PR, x: MergeRead): PR =
    if (x.head != pr.head or (x.at != 0 and x.at < pr.stateReadAt)) pr
    else {
      val readAt = if (x.at != 0) x.at else pr.stateReadAt
      val standing = pr.evidenceAt == pr.stateReadAt and pr.nullReads > 0
      val nulls = if (x.mergeable != "UNKNOWN") 0 else if (standing) pr.nullReads + 1 else 1
      val since = if (x.mergeable != "UNKNOWN") 0 else if (standing) pr.nullSince else readAt
      { ...pr, mergeable: x.mergeable, mergeState: x.state, requested: x.requested, headChecks: x.checks,
        nullReads: nulls, nullSince: since, evidenceAt: readAt, stateReadAt: readAt, stateHead: x.head }
    }
  // The pushes-first order of a delivered history: every push, in delivery order, before every
  // other fact, each other fact in its own order, through the same handlers.
  pure def factPR(pr: PR, x: Ev): PR =
    if (x.k == "push") ApplyPush(pr, PUSHES[x.i])
    else if (x.k == "sync") applySync(pr, SYNCS[x.i])
    else if (x.k == "follow-sync") applySync(pr, followSync(x.i))
    else if (x.k == "settle") ApplyCheckSettlement(pr, SETTLES[x.i]).pr
    else if (x.k == "reopen") Reopen(pr, REOPENS[x.i])
    else pr
  pure def pushesFirst(log: List[Ev]): PR = {
    val pushed = log.foldl(FOLD0.pr, (pr, x) => if (x.k == "push") ApplyPush(pr, PUSHES[x.i]) else pr)
    log.foldl(pushed, (pr, x) => if (x.k == "push") pr else factPR(pr, x))
  }
  // The released worker's wake: today's rule for a settlement that applies at the head
  // (wakeOnSettlement), and p5c's for a kept settlement its head's arrival applies.
  pure def woken(f: FoldLane, wake: bool): FoldLane =
    if (wake and f.released) { ...f, released: false, wakes: cap(f.wakes + 1, 3) } else f
  pure def keptApplied(before: PR, after: PR): bool =
    after.head != before.head and before.early.foldl(false, (b, e) => b or e.head == after.head)
      and fenceEntry(after) != fenceEntry(before) and after.checkedHead == after.head
  pure def foldStep(f: FoldLane, e: Ev): FoldLane =
    if (e.k == "push") { ...f, pr: ApplyPush(f.pr, PUSHES[e.i]), log: f.log.append(e) }
    else if (e.k == "sync") {
      val pr = applySync(f.pr, SYNCS[e.i])
      woken({ ...f, pr: pr, log: f.log.append(e) }, keptApplied(f.pr, pr) and FAULT != "early-unwoken")
    }
    else if (e.k == "settle") {
      val c = SETTLES[e.i]
      val s = ApplyCheckSettlement(f.pr, c)
      woken({ ...f, pr: s.pr, log: f.log.append(e) }, s.changed and s.pr.checkedHead == c.head and s.pr.head == c.head)
    }
    else if (e.k == "reopen") { ...f, pr: Reopen(f.pr, REOPENS[e.i]), log: f.log.append(e) }
    else if (e.k == "read") { ...f, pr: applyRead(f.pr, READS[e.i]) }
    else if (e.k == "release") { ...f, released: true }
    // followHead (daemon/pull_request_reads.go): the read of GitHub and of the record, then each
    // fact it applies - the pushes GitHub's activity shows, then the synchronize - carrying the head
    // and the clock it read, which the handler compares with the record inside the fact lock and
    // writes nothing when either moved (p4, R3). The fault applies them unfenced, as 5dd96109.
    else if (e.k == "follow-begin")
      if (FOLLOWS[e.i].head == f.pr.head) f
      else { ...f, follow: { active: true, head: FOLLOWS[e.i].head, at: FOLLOWS[e.i].at, seenHead: f.pr.head,
        seenAt: f.pr.headUpdatedAt, pushed: false, dropped: false } }
    else if (e.k == "follow-push") {
      val moved = f.pr.head != f.follow.seenHead or f.pr.headUpdatedAt != f.follow.seenAt
      val p = activityPush(f.follow.seenHead, f.follow.head)
      if (moved and FAULT != "follow-unfenced") { ...f, follow: { ...f.follow, pushed: true, dropped: true } }
      else if (p < 0 or HeadPushKnown(f.pr, f.follow.head)) { ...f, follow: { ...f.follow, pushed: true } }
      else { ...f, pr: ApplyPush(f.pr, PUSHES[p]), log: f.log.append(ev("push", p)), follow: { ...f.follow, pushed: true } }
    }
    else if (e.k == "follow-sync") {
      val moved = f.pr.head != f.follow.seenHead or f.pr.headUpdatedAt != f.follow.seenAt
      val i = if (f.follow.head == FOLLOWS[0].head) 0 else 1
      if (moved and FAULT != "follow-unfenced") { ...f, follow: { ...NO_FOLLOW, dropped: true } }
      else {
        val pr = applySync(f.pr, { head: f.follow.head, before: "", sender: "", at: f.follow.at })
        woken({ ...f, pr: pr, log: f.log.append(ev("follow-sync", i)), follow: NO_FOLLOW }, keptApplied(f.pr, pr) and FAULT != "early-unwoken")
      }
    }
    else f
  pure def foldEnabled(f: FoldLane, e: Ev): bool =
    if (e.k == "follow-begin") not(f.follow.active)
    else if (e.k == "follow-push") f.follow.active and not(f.follow.pushed)
    else if (e.k == "follow-sync") f.follow.active and f.follow.pushed
    else if (e.k == "release") not(f.released)
    else true
  pure val FOLD_EVENTS: Set[Ev] =
    PUSHES.indices().map(i => ev("push", i)).union(SYNCS.indices().map(i => ev("sync", i)))
      .union(SETTLES.indices().map(i => ev("settle", i))).union(REOPENS.indices().map(i => ev("reopen", i)))
      .union(READS.indices().map(i => ev("read", i))).union(FOLLOWS.indices().map(i => ev("follow-begin", i)))
      .union(Set(ev("follow-push", 0), ev("follow-sync", 0), ev("release", 0)))

  // ---------------------------------------------------------------------------------------------
  // The review lane. Time is in units of the daemon's own bounds, scaled: SKEW (answerSkew) < the
  // second read of an unmergeable head (30 s) < the pass's read again of an undecided round < the
  // put-off merge ask's bound (two hours); the README gives the code's values.
  // ---------------------------------------------------------------------------------------------
  pure val SKEW = 1
  pure val SECOND_READ = 2
  pure val REREAD = 3
  pure val RESET = 2
  pure val CONFIRM = 1
  pure val PUT_OFF = 3
  pure val DEFAULT_BASE = "main"
  // A review as GitHub holds it. author: "own" (the review App, the reviewer's session), "other"
  // (the review App, another session), "writer" (a person with write access), "stranger".
  // footerHead and footerEntry are the Legion footer's; commit is GitHub's commit_id at submission.
  type GReview = { id: int, at: int, author: str, state: str, footerHead: str, footerEntry: int, commit: str }
  type Kind = { author: str, state: str, footer: str, entry: str }
  pure val GREVIEWS: List[Kind] = [
    { author: "own", state: "APPROVED", footer: "head", entry: "current" },
    { author: "own", state: "CHANGES_REQUESTED", footer: "head", entry: "current" },
    { author: "writer", state: "APPROVED", footer: "none", entry: "none" },
    { author: "other", state: "APPROVED", footer: "head", entry: "current" },
    { author: "stranger", state: "CHANGES_REQUESTED", footer: "none", entry: "none" },
    { author: "own", state: "APPROVED", footer: "head", entry: "none" } ]
  type Notice = { kind: str, cause: str, head: str, named: List[int] }
  type Row = { completed: bool, completedAt: int, commit: str, dstate: str, dhead: str, person: bool, refused: str,
    entry: int, raisedAt: int, ownMoved: bool }
  type Login = { author: str, state: str, commit: str, atHead: bool }
  type ReviewLane = {
    phase: str, lingering: bool, pr: PR, prState: str, base: str, mergedBase: str,
    seenAt: int, seenId: int, row: Row,
    reviews: List[GReview], ghMerged: bool, ghBase: str, ghState: str, ciRunning: bool,
    applied: Set[(str, int)], acted: Set[int], actedNow: Set[int], applies: List[int],
    rounds: int, notices: List[Notice], logins: List[Login], clock: int,
    readFails: bool, limitedUntil: int, refusedRead: bool, owedRead: bool,
    rereadDue: int, unmergeable: { head: str, at: int }, ladder: bool, ladderRead: str,
    baseReads: int, baseReadAt: int, stackedMoved: bool, stackedAsked: bool,
    putOff: bool, putOffAt: int, conflictOwed: bool, asks: int, released2h: bool, aggregateFirst: bool, settledTold: bool,
    readyRefused: bool, toldOtherBase: int }
  pure val ROW0: Row = { completed: false, completedAt: 0, commit: "", dstate: "", dhead: "", person: false, refused: "",
    entry: 1, raisedAt: 0, ownMoved: false }
  pure val REVIEW_SETTLES: List[Settlement] = [
    { ...NO_SETTLEMENT, head: "h1", runsSet: true, runs: [ran("A", 1), ran("B", 1)], generation: 1, snapshot: "ok" },
    { ...NO_SETTLEMENT, head: "h1", runsSet: true, runs: [ran("A", 1), skipped("B", 1), skipped("C", 1)], generation: 1, snapshot: "agg" },
    { ...NO_SETTLEMENT, head: "h1", runsSet: true, runs: [ran("A", 2)], generation: 2, snapshot: "red", failing: ["A"] },
    { ...NO_SETTLEMENT, head: "h2", runsSet: true, runs: [ran("A", 1)], generation: 1, snapshot: "h2ok" } ]
  pure val REVIEW0: ReviewLane = {
    phase: "reviewing", lingering: false, pr: emptyPR("h1", 1), prState: "open", base: DEFAULT_BASE, mergedBase: "",
    seenAt: 0, seenId: 0, row: ROW0,
    reviews: [], ghMerged: false, ghBase: "", ghState: "unknown", ciRunning: false,
    applied: Set(), acted: Set(), actedNow: Set(), applies: [],
    rounds: 0, notices: [], logins: [], clock: 1,
    readFails: false, limitedUntil: 0, refusedRead: false, owedRead: false,
    rereadDue: 0, unmergeable: { head: "", at: 0 }, ladder: false, ladderRead: "",
    baseReads: 0, baseReadAt: 0, stackedMoved: false, stackedAsked: false,
    putOff: false, putOffAt: 0, conflictOwed: false, asks: 0, released2h: false, aggregateFirst: false, settledTold: false,
    readyRefused: false, toldOtherBase: 0 }

  pure def deciding(state: str): bool = state == "APPROVED" or state == "CHANGES_REQUESTED"
  pure def isApp(g: GReview): bool = g.author == "own" or g.author == "other"
  // record.ReviewOrder.After: submission times decide, then review ids.
  pure def orderAfter(at: int, id: int, seenAt: int, seenId: int): bool =
    if (at != 0 and seenAt != 0 and at != seenAt) at > seenAt else id > seenId
  // RefusesRound: who wrote the review (DecidesRound), a person's review read from GitHub's list,
  // and the head the review App's footer names. "" when it may decide.
  pure def refusal(r: ReviewLane, g: GReview, fromList: bool): str =
    if (g.author == "stranger") "author"
    else if (g.author == "other") "session"
    else if (g.author == "writer") (if (fromList) "list" else "")
    else if (g.footerHead == "") "no-head"
    else if (g.footerHead != r.pr.head) "other-head"
    else ""
  pure def refusedAtThisHead(reason: str): bool = reason == "no-head" or reason == "other-head"
  // earlierRound, as INFRA-3498 R16 makes it: a review-App review decides only the round whose
  // entry its footer names; a person's, only one whose entry was raised before it was submitted
  // (within answerSkew). The fault keeps 5dd96109's rule: a review-App review is of an earlier
  // round only when its footer names another entry and it was submitted before the raise.
  pure def earlierRound(r: ReviewLane, g: GReview): bool =
    if (isApp(g))
      (if (FAULT == "entry-ignored") g.footerEntry != 0 and g.footerEntry != r.row.entry and g.at < r.row.raisedAt - SKEW
       else g.footerEntry != r.row.entry)
    else g.at != 0 and r.row.raisedAt != 0 and g.at < r.row.raisedAt - SKEW
  pure def hasReview(r: ReviewLane, id: int): bool = r.reviews.foldl(false, (b, g) => b or g.id == id)
  pure def reviewOf(r: ReviewLane, id: int): GReview = {
    val kind = GREVIEWS[id - 1]
    // A delivered envelope supplies these fields even if GitHub holds no such review. Production
    // confirmation must reject that envelope; invalidating its footer here would hide the case.
    val envelope = { id: id, at: r.clock, author: kind.author, state: kind.state,
      footerHead: if (kind.footer == "head") r.pr.head else "",
      footerEntry: if (kind.entry == "current") r.row.entry else 0, commit: r.pr.head }
    r.reviews.foldl(envelope, (acc, g) => if (g.id == id) g else acc)
  }
  // classify.ApprovalStands with workflow's round (reviewRound), as R15 and R19 make it.
  pure def mergeOutcome(pr: PR): str =
    if (Set("clean", "unstable", "has_hooks").contains(pr.mergeState)) "ends"
    else if (pr.mergeState == "" or not(ChecksConcludedOnHead(pr))) "quiet"
    else if (pr.mergeState != "blocked" and pr.mergeState != "unknown") "told"
    else if (pr.mergeState == "unknown" or pr.mergeable != "MERGEABLE" or pr.headChecks == "" or pr.requested < 0) "quiet"
    else if (pr.requested > 0) "told"
    else "ends"
  type Round = { outcome: str, cause: str, head: str }
  pure val OPEN_ROUND: Round = { outcome: "", cause: "", head: "" }
  // A merge into a branch that is not the default one is no merge of the issue (R22): its round
  // waits as a closed pull request's does.
  pure def mergedHere(r: ReviewLane): bool = r.prState == "merged" and r.mergedBase == DEFAULT_BASE
  pure def roundOf(r: ReviewLane): Round =
    if (r.phase != "reviewing") OPEN_ROUND
    else if (r.row.completed and mergedHere(r) and FAULT != "merged-waits") { outcome: "approved", cause: "", head: r.pr.head }
    else if (r.row.dstate == "changes_requested") { outcome: "rejected", cause: "", head: r.pr.head }
    else if (r.row.dstate == "approved" and ApprovalStands(r.pr, r.row.dhead)) {
      if (not(r.row.completed) and (r.row.person or FAULT != "approval-before-completion")) OPEN_ROUND
      else if (r.row.person and r.row.commit != r.row.dhead) { outcome: "stuck", cause: "other-code", head: r.pr.head }
      else if (r.prState == "closed" or (r.prState == "merged" and not(mergedHere(r)))) OPEN_ROUND
      else if (r.prState == "merged") { outcome: "approved", cause: "", head: r.pr.head }
      else {
        val o = mergeOutcome(r.pr)
        if (o == "ends") { outcome: "approved", cause: "", head: r.pr.head }
        else if (o == "told") { outcome: "stuck", cause: "merge-state", head: r.pr.head }
        else OPEN_ROUND
      }
    }
    else if (not(r.row.completed)) OPEN_ROUND
    else if (r.row.dstate == "") { outcome: "stuck", cause: "undecided", head: r.pr.head }
    else if (ApprovalSetAside(r.pr, r.row.dhead)) { outcome: "stuck", cause: "other-code", head: r.pr.head }
    else OPEN_ROUND
  pure def notice(r: ReviewLane, n: Notice): ReviewLane = { ...r, notices: r.notices.append(n) }
  // settleRound and settleReview: a request for changes ends the round back to implementing and
  // counts it, unless the tree lingers; an approval ends it into accepting, telling the owning
  // architect (R21); a stuck round is told once for each way it is stuck (stuckAs), a head GitHub
  // will not merge only once a second read 30 s later still finds it (R20).
  pure def settleRound(r: ReviewLane, before: Round, named: List[int]): ReviewLane = {
    val round = roundOf(r)
    if (r.lingering) r
    else if (round.outcome == "rejected") { ...r, phase: "implementing", rounds: cap(r.rounds + 1, 3) }
    else if (round.outcome == "approved") {
      val moved = { ...r, phase: "accepting" }
      if (FAULT == "accepting-untold" and r.pr.mergeState != "" and r.row.completed and r.row.completedAt < r.clock) moved
      else notice(moved, { kind: "phase-finished", cause: "accepting", head: r.pr.head, named: [] })
    }
    else if (round.outcome == "stuck" and round.cause == "merge-state") {
      val toldHead = r.notices.foldl(false, (b, n) => b or (n.cause == "merge-state" and n.head == round.head))
      if (toldHead or r.lingering) r
      else if (FAULT == "first-read-tells" or (r.unmergeable.head == round.head and r.clock - r.unmergeable.at >= SECOND_READ))
        notice(r, { kind: "review-stuck", cause: "merge-state", head: round.head, named: [] })
      else if (r.unmergeable.head == round.head) r
      else { ...r, unmergeable: { head: round.head, at: r.clock } }
    }
    else if (round.outcome == "stuck" and not(round == before) and not(r.lingering))
      notice(r, { kind: "review-stuck", cause: round.cause, head: round.head, named: named })
    else r
  }
  // workflow's review, after intake's dedup of the event id and, as R12 makes it, GitHub's
  // confirmation that it holds the review. A deciding review of an earlier round writes nothing; a
  // refused one writes its this-head refusal on a row no decision holds; an accepted one advances
  // ReviewSeen and, while the issue stands in reviewing, records the round's decision.
  pure def review(r: ReviewLane, id: int, eventId: (str, int), fromList: bool): ReviewLane =
    if (r.applied.contains(eventId)) r
    else {
      val r1 = { ...r, applied: r.applied.union(Set(eventId)) }
      if (not(hasReview(r, id)) and FAULT != "unconfirmed") r1
      else {
        val g = reviewOf(r, id)
        val before = roundOf(r1)
        val decides = deciding(g.state)
        if (decides and earlierRound(r1, g)) r1
        else {
          val why = if (decides) refusal(r1, g, fromList) else ""
          if (not(decides) or why != "") {
            val kept = if (refusedAtThisHead(why) and r1.row.dstate == "") { ...r1, row: { ...r1.row, refused: why } } else r1
            settleRound(kept, before, [])
          }
          else if (not(orderAfter(g.at, g.id, r1.seenAt, r1.seenId)) and not(fromList and FAULT == "list-ignores-order")) r1
          else {
            val seen = { ...r1, seenAt: g.at, seenId: if (FAULT == "review-not-seen") 0 else g.id }
            if (seen.phase != "reviewing") seen
            else if (FAULT == "late-cr-ignored" and g.state == "CHANGES_REQUESTED" and r1.row.completed and g.at < r1.row.completedAt) seen
            else {
              val own = g.author == "own"
              val decided = { ...seen, acted: seen.acted.union(Set(g.id)), actedNow: seen.actedNow.union(Set(g.id)),
                row: { ...seen.row, dstate: if (g.state == "APPROVED") "approved" else "changes_requested",
                  dhead: if (own) g.footerHead else g.commit, person: not(own), ownMoved: own and g.state == "CHANGES_REQUESTED" } }
              settleRound(decided, before, [])
            }
          }
        }
      }
    }
  // The daemon's read of a pull request's reviews (readReviews, reviewToApply), which the pass, the
  // read again of an undecided round (R8) and the completion's read (R1) share: GitHub's list in
  // ReviewOrder, newest first, the first deciding review above ReviewSeen that RefusesRound takes.
  pure def newerThan(a: GReview, b: GReview): bool = orderAfter(a.at, a.id, b.at, b.id)
  pure def candidates(r: ReviewLane): List[GReview] =
    r.reviews.select(g => deciding(g.state) and (orderAfter(g.at, g.id, r.seenAt, r.seenId) or FAULT == "list-ignores-order"))
  pure def counts(r: ReviewLane, g: GReview): bool = refusal(r, g, true) == "" and not(earlierRound(r, g))
  pure def newestCounting(r: ReviewLane): int =
    candidates(r).foldl(0, (best, g) => if (counts(r, g) and (best == 0 or newerThan(g, reviewOf(r, best)))) g.id else best)
  pure def oldestCounting(r: ReviewLane): int =
    candidates(r).foldl(0, (best, g) => if (counts(r, g) and (best == 0 or newerThan(reviewOf(r, best), g))) g.id else best)
  // R4: the reviews the read set aside, newest first, at most three.
  pure def setAside(r: ReviewLane): List[int] = {
    val aside = candidates(r).select(g => not(counts(r, g)))
    val sorted = range(0, aside.length()).foldl([], (acc, k) => {
      val pick = aside.select(g => not(acc.foldl(false, (b, i) => b or i == g.id))).foldl(0, (best, g) =>
        if (best == 0 or newerThan(g, reviewOf(r, best))) g.id else best)
      if (pick == 0) acc else acc.append(pick)
    })
    if (sorted.length() > 3) sorted.slice(0, 3) else sorted
  }
  // R13: the newest review of each login, with its state and commit.
  pure def loginOf(g: GReview): str = if (isApp(g)) "app" else g.author
  pure def loginsOf(r: ReviewLane): List[Login] =
    Set("app", "writer", "stranger").fold([], (acc, who) => {
      val mine = r.reviews.select(g => loginOf(g) == who)
      if (mine.length() == 0) acc
      else {
        val pick = mine.foldl(mine[0], (best, g) => if (FAULT == "first-per-login") best else if (newerThan(g, best)) g else best)
        acc.append({ author: who, state: pick.state, commit: pick.commit, atHead: pick.commit == r.pr.head })
      }
    })
  // One read of the list: a rate limit refuses it, and the refused read is owed after the reset
  // (R17); otherwise the record takes each login's newest review and the newest review that counts.
  pure def readList(r: ReviewLane, pickOldest: bool): ReviewLane =
    if (r.clock < r.limitedUntil) { ...r, refusedRead: true, owedRead: FAULT != "rate-drop" }
    else {
      val listed = { ...r, refusedRead: false, owedRead: false, logins: loginsOf(r) }
      val id = if (pickOldest) oldestCounting(r) else newestCounting(r)
      if (id == 0) listed else { ...review(listed, id, ("review-read", id), true), applies: listed.applies.append(id) }
    }
  // R8: a completed, undecided round of an open pull request is read again within REREAD.
  pure def scheduleReread(r: ReviewLane): ReviewLane =
    if (r.phase == "reviewing" and r.row.completed and r.row.dstate == "" and r.prState == "open" and FAULT != "no-reread")
      { ...r, rereadDue: if (r.rereadDue == 0) r.clock + REREAD else r.rereadDue }
    else { ...r, rereadDue: 0 }
  // The handoff's read of the pull request (R11): an unknown answer climbs the ladder until GitHub
  // answers.
  pure def handoffRead(r: ReviewLane): ReviewLane =
    if (r.ghState == "unknown" and FAULT != "no-ladder") { ...r, ladder: true, ladderRead: "unknown" }
    else { ...r, ladder: false, ladderRead: r.ghState }
  // The reviewer's completion (engine's handoff, api's answerCompletion), as R1, R5, R9 and R18
  // make it: refused while the tree lingers and for an entry already completed; recorded with no
  // move when the reviewer's own request for changes moved the issue first; in reviewing with an
  // open pull request, GitHub's reviews are read first and a deciding review the record lacks is
  // applied, a failed read leaving the completion applied as today; then the round is settled and
  // the stuck notice names the reviews the read set aside.
  pure def complete(r: ReviewLane, named: bool): ReviewLane =
    if (r.lingering and FAULT != "linger-moves") r
    else if (r.row.completed) r
    else if (r.phase == "implementing" and r.row.ownMoved)
      (if (FAULT == "own-move-refused") r else { ...r, row: { ...r.row, completed: true, completedAt: r.clock } })
    else if (r.phase != "reviewing") r
    else if (r.readFails and FAULT == "read-refuses") r
    else {
      val reads = r.prState == "open" and not(r.readFails) and FAULT != "no-completion-read"
      val read = if (reads) readList(r, FAULT == "completion-reads-oldest") else r
      val aside = if (not(reads) or read.refusedRead) [] else (if (FAULT == "names-none") [] else setAside(r))
      val before = roundOf(read)
      val done = { ...read, row: { ...read.row, completed: true, completedAt: read.clock, commit: if (named) read.pr.head else "" } }
      scheduleReread(handoffRead(settleRound(done, before, aside)))
    }
  // workflow's merged, as R12 and R22 make it: a merge GitHub confirms is recorded with its head and
  // base; into the default branch it closes an issue in merging; into another branch it closes
  // nothing and tells the architect once; then the round is settled (R19).
  pure def merged(r: ReviewLane): ReviewLane =
    if (r.prState == "merged") r
    else if (not(r.ghMerged) and FAULT != "unconfirmed") r
    else {
      val before = roundOf(r)
      val m = { ...r, prState: "merged", mergedBase: r.ghBase, pr: { ...r.pr, pushes: [] } }
      if (r.lingering) m
      else if (r.ghBase != DEFAULT_BASE and FAULT != "any-base-closes")
        { ...m, toldOtherBase: if (r.toldOtherBase == 0) 1 else r.toldOtherBase }
      else if (r.phase == "merging") { ...m, phase: "done" }
      else settleRound(m, before, [])
    }
  pure def enterReview(r: ReviewLane): ReviewLane =
    handoffRead({ ...r, phase: "reviewing", row: { ...ROW0, entry: r.row.entry + 1, raisedAt: r.clock }, rereadDue: 0, unmergeable: { head: "", at: 0 } })
  pure def headMoved(r: ReviewLane, pr: PR): ReviewLane = {
    val before = roundOf(r)
    settleRound({ ...r, pr: pr }, before, [])
  }
  pure val R_PUSH = { before: "h1", sha: "h2", app: false, sender: "a" }
  pure def reviewStep(r0: ReviewLane, e: Ev): ReviewLane = {
    val r = { ...r0, actedNow: Set() }
    if (r.lingering and Set("readmit", "impl-handoff", "test-handoff", "sign-off", "retro-done").contains(e.k)) r
    else if (e.k == "submit") {
      val k = GREVIEWS[e.i]
      val g = { id: e.i + 1, at: r.clock, author: k.author, state: k.state,
        footerHead: if (k.footer == "head") r.pr.head else "", footerEntry: if (k.entry == "current") r.row.entry else 0, commit: r.pr.head }
      { ...r, reviews: r.reviews.append(g) }
    }
    else if (e.k == "deliver") review(r, e.i + 1, ("webhook", e.i + 1), false)
    else if (e.k == "pass") readList(r, false)
    else if (e.k == "reread") scheduleReread({ ...readList(r, false), rereadDue: 0 })
    else if (e.k == "owed-read") readList(r, false)
    else if (e.k == "complete") complete(r, e.i == 0)
    else if (e.k == "read-fails") { ...r, readFails: not(r.readFails) }
    else if (e.k == "rate-limit") { ...r, limitedUntil: r.clock + RESET }
    else if (e.k == "linger") { ...r, lingering: true }
    else if (e.k == "readmit") enterReview({ ...r, seenAt: r.seenAt })
    else if (e.k == "push") headMoved(r, ApplyPush(r.pr, R_PUSH))
    else if (e.k == "sync") headMoved(r, applySync(r.pr, SYNCS[1]))
    else if (e.k == "gh-state") { ...r, ghState: ["clean", "behind", "unknown"][e.i] }
    else if (e.k == "merge-read") {
      val m = { ...r, pr: applyRead(r.pr, { head: r.pr.head, mergeable: if (r.ghState == "unknown") "UNKNOWN" else "MERGEABLE",
        state: r.ghState, at: r.clock, requested: 0, checks: "concluded" }), conflictOwed: false,
        asks: if (r.conflictOwed and not(r.ciRunning) and hasStr(r.pr.failing, "A")) cap(r.asks + 1, 3) else r.asks,
        phase: if (FAULT == "conflict-regresses-phase" and Set("accepting", "retro", "merging").contains(r.phase) and r.ghState == "behind")
          "implementing" else r.phase }
      settleRound(m, roundOf(r), [])
    }
    else if (e.k == "ladder-read") handoffRead(r)
    else if (e.k == "settle") {
      val c = REVIEW_SETTLES[e.i]
      val s = ApplyCheckSettlement(r.pr, c)
      val told = s.changed and s.pr.checkedHead == s.pr.head
      val runs = s.pr.runs.select(x => x.head == s.pr.head)
      val ranOne = runs.select(x => x.conclusion != "skipped").length() == 1 and runs.select(x => x.conclusion == "skipped").length() > 0
      val settledPr = { ...r, pr: s.pr, ciRunning: if (c.head == r.pr.head) false else r.ciRunning, settledTold: told,
        aggregateFirst: told and ranOne and FAULT != "aggregate-unsaid" }
      // R8 of INFRA-5221: the settlement that ends a put-off ask asks the merge-state read, which
      // asks the merge only while the required check is still not green.
      if (r.putOff and c.head == r.pr.head) { ...settledPr, putOff: false, conflictOwed: true }
      else settledPr
    }
    else if (e.k == "ci-start") { ...r, ciRunning: true }
    else if (e.k == "conflict-read") {
      if (Set("testing", "reviewing").contains(r.phase) and r.ciRunning and FAULT != "ask-while-ci-runs")
        { ...r, putOff: true, putOffAt: r.clock }
      else { ...r, asks: cap(r.asks + 1, 3) }
    }
    else if (e.k == "base-push")
      if (r.prState == "open" and Set("testing", "reviewing", "accepting", "retro", "merging").contains(r.phase))
        { ...r, baseReads: 2, baseReadAt: r.clock } else r
    else if (e.k == "base-read")
      if (r.ghState != "unknown" and r.baseReads == 2 and FAULT == "one-base-read") { ...r, baseReads: 0 }
      else { ...r, baseReads: r.baseReads - 1, baseReadAt: r.clock }
    else if (e.k == "issue-branch-push")
      if (FAULT == "issue-branch-ignored") r else { ...r, stackedMoved: true, stackedAsked: true }
    else if (e.k == "gh-merge") { ...r, ghMerged: true, ghBase: if (e.i == 0) DEFAULT_BASE else "legion/X" }
    else if (e.k == "merged-event") merged(r)
    // READY (the merger's): refused for a base that is not the default branch (R22); otherwise its
    // merge row reads GitHub and records a merge it finds with no webhook (R10).
    else if (e.k == "ready")
      if (r.base != DEFAULT_BASE and FAULT != "any-base-closes") { ...r, readyRefused: true }
      else if (r.ghMerged and FAULT != "read-merge-unrecorded") merged(r)
      else r
    else if (e.k == "retarget") { ...r, base: if (e.i == 0) DEFAULT_BASE else "legion/X" }
    else if (e.k == "impl-handoff") handoffRead({ ...r, phase: "testing" })
    else if (e.k == "test-handoff") enterReview(r)
    else if (e.k == "sign-off") { ...r, phase: "retro" }
    else if (e.k == "retro-done") { ...r, phase: "merging" }
    else if (e.k == "tick") {
      val t = { ...r, clock: r.clock + 1 }
      if (t.putOff and t.clock >= t.putOffAt + PUT_OFF) { ...t, putOff: false, asks: cap(t.asks + 1, 3), released2h: true } else t
    }
    else r
  }
  pure def reviewEnabled(r: ReviewLane, e: Ev): bool =
    if (e.k == "submit") not(hasReview(r, e.i + 1))
    else if (e.k == "reread") r.rereadDue != 0 and r.clock >= r.rereadDue
    else if (e.k == "owed-read") r.owedRead and r.clock >= r.limitedUntil
    // Time passes only once the reads it makes due have run: the scheduler runs a due read before
    // it sleeps past it.
    else if (e.k == "tick") r.clock < 9 and not(r.rereadDue != 0 and r.clock >= r.rereadDue)
      and not(r.owedRead and r.clock >= r.limitedUntil) and not(r.baseReads == 1 and r.clock >= r.baseReadAt + CONFIRM)
    else if (e.k == "ladder-read") r.ladder
    else if (e.k == "base-read") r.baseReads == 2 or (r.baseReads == 1 and r.clock >= r.baseReadAt + CONFIRM)
    else if (e.k == "rate-limit") r.limitedUntil <= r.clock
    else if (e.k == "linger") not(r.lingering)
    else if (e.k == "impl-handoff") r.phase == "implementing"
    else if (e.k == "test-handoff") r.phase == "testing"
    else if (e.k == "sign-off") r.phase == "accepting"
    else if (e.k == "retro-done") r.phase == "retro"
    else if (e.k == "readmit") r.phase != "done"
    else if (e.k == "gh-merge") not(r.ghMerged) and r.prState == "open"
    else if (e.k == "push" or e.k == "sync" or e.k == "conflict-read" or e.k == "ci-start" or e.k == "settle") r.prState == "open"
    else true
  pure val REVIEW_EVENTS: Set[Ev] =
    GREVIEWS.indices().map(i => ev("submit", i)).union(GREVIEWS.indices().map(i => ev("deliver", i)))
      .union(REVIEW_SETTLES.indices().map(i => ev("settle", i)))
      .union(Set(ev("gh-state", 0), ev("gh-state", 1), ev("gh-state", 2), ev("gh-merge", 0), ev("gh-merge", 1),
        ev("complete", 0), ev("complete", 1), ev("retarget", 0), ev("retarget", 1)))
      .union(Set("pass", "reread", "owed-read", "read-fails", "rate-limit", "linger", "readmit", "push", "sync", "merge-read",
        "ladder-read", "ci-start", "conflict-read", "base-push", "base-read", "issue-branch-push", "merged-event", "ready",
        "impl-handoff", "test-handoff", "sign-off", "retro-done", "tick").map(k => ev(k, 0)))

  // ---------------------------------------------------------------------------------------------
  // The gate lane (INFRA-3111): a root's design gate, a person's acts on it and the architect's
  // waits, turns and relaunches. seq is Dispatch's event sequence.
  // ---------------------------------------------------------------------------------------------
  type Task = { kind: str, version: int, seq: int, reason: str }
  type Answer = { kind: str, version: int, seq: int, reason: str }
  type GateLane = { gated: bool, latest: int, approved: int, approvedMark: int, waiting: bool, declaredSeq: int,
    handoutSeq: int, seq: int, told: Set[(int, int)], tasks: List[Task], taken: List[Task], answers: List[Answer],
    handed: Set[int], queued: List[Task] }
  pure val GATE0: GateLane = { gated: false, latest: 0, approved: 0, approvedMark: 0, waiting: false, declaredSeq: 0,
    handoutSeq: 0, seq: 1, told: Set(), tasks: [], taken: [], answers: [], handed: Set(), queued: [] }
  pure def gateOpen(g: GateLane): bool = g.latest > 0 and g.approved == g.latest
  pure def superseded(g: GateLane, version: int, seq: int): bool =
    g.answers.foldl(false, (b, x) => b or (x.kind == "approve" and x.version >= version and x.seq > seq))
  pure def queue(g: GateLane, t: Task): GateLane = { ...g, tasks: g.tasks.append(t), queued: [t] }
  // tellChangesOnce: a changes request reaches the architect once for its version and Dispatch's
  // mark, whether the root waits on a person or works, unless an approval of that version or a later
  // one came after it.
  pure def tellChanges(g: GateLane, version: int, seq: int, reason: str): GateLane =
    if (g.told.contains((version, seq))) g
    else if (superseded(g, version, seq)) { ...g, told: g.told.union(Set((version, seq))) }
    else if (FAULT == "changes-untold" and g.waiting) { ...g, told: g.told.union(Set((version, seq))) }
    else queue({ ...g, told: g.told.union(Set((version, seq))) }, { kind: "changes", version: version, seq: seq, reason: reason })
  pure def gateStep(g0: GateLane, e: Ev): GateLane = {
    val g = { ...g0, queued: [] }
    if (e.k == "register") {
      val v = e.i + 1
      val s = { ...g, seq: g.seq + 1 }
      if (not(g.gated)) { ...s, latest: v, approved: v, approvedMark: 0 }
      // gateRegistered under a gated step: a registration at the version a gate opened under off
      // keeps it open (R-off-gate); 5dd96109's ReviewAfter keeps no approval with an empty mark.
      else if (v == g.approved and (g.approvedMark != 0 or FAULT != "off-closes")) { ...s, latest: v }
      else if (v == g.approved) { ...s, latest: v, approved: 0 }
      else { ...s, latest: if (v > g.latest) v else g.latest }
    }
    else if (e.k == "switch") { ...g, gated: true }
    else if (e.k == "approve") {
      val v = g.latest
      { ...g, seq: g.seq + 1, approved: v, approvedMark: g.seq, answers: g.answers.append({ kind: "approve", version: v, seq: g.seq, reason: "" }) }
    }
    else if (e.k == "changes") {
      val v = g.latest
      val reason = if (e.i == 0) "revise" else "another reason"
      tellChanges({ ...g, seq: g.seq + 1, answers: g.answers.append({ kind: "changes", version: v, seq: g.seq, reason: reason }) }, v, g.seq, reason)
    }
    // A seed, a registration or a catch-up that delivers an earlier changes request again: it is
    // told by the same once-only rule. The fault keys it on the earlier request alone, as the
    // sender INFRA-3111 measured did, so it is told again after a later approval.
    else if (e.k == "replay-changes") {
      val old = g.answers.select(x => x.kind == "changes")
      if (old.length() == 0) g
      else if (FAULT == "superseded-told") queue(g, { kind: "changes", version: old[0].version, seq: old[0].seq, reason: old[0].reason })
      else tellChanges(g, old[0].version, old[0].seq, old[0].reason)
    }
    else if (e.k == "answer" or e.k == "version-hand-back") { ...g, seq: g.seq + 1,
      answers: g.answers.append({ kind: "answer", version: g.latest, seq: g.seq,
        reason: if (e.k == "answer") "answered" else "version" }) }
    else if (e.k == "hand-back") { ...g, seq: g.seq + 1, waiting: true, declaredSeq: g.seq }
    // A turn of the architect takes every task handed to it; what the record holds handed out
    // advances to the sequence the turn took (StartHandout).
    else if (e.k == "turn") { ...g, taken: g.taken.concat(g.tasks), tasks: [], waiting: false,
      handoutSeq: if (FAULT == "resume-repeats") g.handoutSeq else g.seq }
    else if (e.k == "relaunch") g
    // ReconcileAwaiting and ResumeAwaitedRoot: a root waiting on a person whose newest answer came
    // after the wait began and after what it was handed is resumed once with it.
    else if (e.k == "reconcile") {
      val since = if (FAULT == "old-answer-resumes") 0 else g.declaredSeq
      val due = g.answers.select(x => x.kind == "answer" and x.seq > since and x.seq > g.handoutSeq)
      if (due.length() == 0 or (not(g.waiting) and FAULT != "resume-repeats")) g
      else {
        val x = due[due.length() - 1]
        if (g.handed.contains(x.seq) and FAULT != "resume-repeats") g
        else queue({ ...g, handed: g.handed.union(Set(x.seq)) }, { kind: "resume", version: x.version, seq: x.seq, reason: x.reason })
      }
    }
    else g
  }
  pure def gateEnabled(g: GateLane, e: Ev): bool =
    if (e.k == "approve" or e.k == "changes") g.latest > 0 and g.seq < 12
    else if (Set("register", "answer", "version-hand-back", "hand-back").contains(e.k)) g.seq < 12
    else if (e.k == "switch") not(g.gated)
    else true
  pure val GATE_EVENTS: Set[Ev] = Set(ev("register", 0), ev("register", 1), ev("switch", 0), ev("approve", 0), ev("changes", 0), ev("changes", 1),
    ev("replay-changes", 0), ev("answer", 0), ev("version-hand-back", 0), ev("hand-back", 0), ev("turn", 0), ev("relaunch", 0), ev("reconcile", 0))

  // ---------------------------------------------------------------------------------------------
  // The admission lane (INFRA-3877) and the retire of a closable tree (R3). A root R waits on X and
  // Y; a held child C waits on R; M is a recorded member of tree T; W is a member of the closable
  // tree whose root's answer the retire takes.
  // ---------------------------------------------------------------------------------------------
  type AdmitLane = { xDone: bool, yDone: bool, childHeld: bool, holdOn: bool, blocked: bool, started: bool,
    loggedWait: Set[str], logs: int, passes: int, catchUp: bool, catchUpEvents: int,
    mParent: str, mLabelled: bool, mTree: str, mPhase: str, mAdoptable: bool, beneath: bool,
    wLive: bool, retired: bool, released: bool, refusedClose: bool }
  pure val ADMIT0: AdmitLane = { xDone: false, yDone: false, childHeld: false, holdOn: false, blocked: true, started: false,
    loggedWait: Set(), logs: 0, passes: 0, catchUp: false, catchUpEvents: 0,
    mParent: "T", mLabelled: true, mTree: "T", mPhase: "implementing", mAdoptable: false, beneath: true,
    wLive: false, retired: false, released: false, refusedClose: false }
  pure def waitsOn(a: AdmitLane): Set[str] =
    (if (a.xDone) Set() else Set("X")).union(if (a.yDone) Set() else Set("Y"))
  // blockers.JudgeLine: the root's own blockers are read whichever pass first loaded its row
  // (R1); the fault keeps the second pass's skip of a key the first loaded as a child's blocker.
  pure def judgedBlocked(a: AdmitLane): bool =
    if (a.childHeld and FAULT == "blockers-skipped") true else waitsOn(a).size() > 0
  // One admission pass (promote): R is judged, started at its place once it waits on nothing, and
  // its wait is logged when it begins, again only when what it waits on changes, and once at its
  // end (R3). A pass a hold stops reaches no issue.
  pure def pass(a: AdmitLane): AdmitLane = {
    val counted = { ...a, passes: a.passes + 1 }
    if (a.holdOn or a.started) counted
    else {
      val blocked = judgedBlocked(a)
      val waits = if (blocked) waitsOn(a).union(if (waitsOn(a).size() == 0) Set("?") else Set()) else Set()
      val changed = waits != a.loggedWait or FAULT == "log-every-pass"
      { ...counted, blocked: blocked, started: not(blocked), loggedWait: waits,
        logs: if (changed) counted.logs + 1 else counted.logs }
    }
  }
  // Admission.Apply after a fact (R6): a fact runs the pass only where its transaction wrote a
  // record admission reads; a catch-up's events run none until its end (R4).
  pure def afterFact(a: AdmitLane, wrote: bool): AdmitLane =
    if (a.catchUp and FAULT != "pass-per-catch-up-event") a
    else if (wrote or FAULT == "pass-every-fact") pass(a) else a
  pure def admitStep(a: AdmitLane, e: Ev): AdmitLane =
    if (e.k == "x-done") afterFact({ ...a, xDone: true }, true)
    else if (e.k == "y-done") afterFact({ ...a, yDone: true }, true)
    else if (e.k == "child-held") afterFact({ ...a, childHeld: true }, true)
    else if (e.k == "fact-noop") afterFact(a, false)
    else if (e.k == "tick") pass(a)
    else if (e.k == "hold") { ...a, holdOn: not(a.holdOn) }
    else if (e.k == "catch-up-begin") { ...a, catchUp: true, catchUpEvents: 0 }
    else if (e.k == "catch-up-event") afterFact({ ...a, catchUpEvents: a.catchUpEvents + 1 }, true)
    else if (e.k == "catch-up-end") pass({ ...a, catchUp: false })
    // R5: Dispatch clears M's parent, or moves it under another live tree U.
    else if (e.k == "parent-cleared") { ...a, mParent: "" }
    else if (e.k == "parent-moved") { ...a, mParent: "U", mLabelled: false }
    // ReenterChild at M's todo: a member whose chain no longer reaches its tree's root leaves it - a
    // labelled one runs as a root of its own, an unlabelled one whose chain reaches another live tree
    // stands at done for that tree to adopt; the fault keeps the old tree.
    else if (e.k == "todo")
      if (a.mParent == "T" or FAULT == "keeps-old-tree") { ...a, mPhase: "admitted" }
      else if (a.mLabelled) { ...a, mTree: "M", mPhase: "admitted", beneath: false }
      else if (a.mParent == "U") { ...a, mTree: "", mPhase: "done", mAdoptable: true, beneath: false }
      else { ...a, mTree: "", mPhase: "done", beneath: false }
    // The retire of the closable tree (R3, p4): the answer reads every member inside the transaction
    // that retires, and the runtime's release comes after the commit.
    else if (e.k == "admit-member") { ...a, wLive: true }
    else if (e.k == "member-ends") { ...a, wLive: false }
    else if (e.k == "close")
      if (FAULT == "release-before-retire" and not(a.retired)) { ...a, released: true, retired: not(a.wLive) }
      else if (a.wLive and FAULT != "retire-reads-root") { ...a, refusedClose: true }
      else { ...a, retired: true }
    else if (e.k == "release") { ...a, released: true }
    else a
  pure def admitEnabled(a: AdmitLane, e: Ev): bool =
    if (e.k == "x-done") not(a.xDone)
    else if (e.k == "y-done") not(a.yDone)
    else if (e.k == "child-held") not(a.childHeld)
    else if (e.k == "catch-up-begin") not(a.catchUp)
    else if (e.k == "catch-up-event" or e.k == "catch-up-end") a.catchUp
    else if (e.k == "parent-cleared" or e.k == "parent-moved") a.mParent == "T" and a.mPhase == "implementing"
    else if (e.k == "todo") a.mPhase == "implementing"
    else if (e.k == "admit-member") not(a.wLive) and not(a.retired)
    else if (e.k == "member-ends") a.wLive
    else if (e.k == "close") not(a.retired)
    else if (e.k == "release") a.retired and not(a.released)
    else true
  pure val ADMIT_EVENTS: Set[Ev] = Set("x-done", "y-done", "child-held", "fact-noop", "tick", "hold", "catch-up-begin",
    "catch-up-event", "catch-up-end", "parent-cleared", "parent-moved", "todo", "admit-member", "member-ends", "close", "release")
    .map(k => ev(k, 0))

  // ---------------------------------------------------------------------------------------------
  // The state and its step.
  // ---------------------------------------------------------------------------------------------
  type S = { lane: str, f: FoldLane, r: ReviewLane, g: GateLane, a: AdmitLane }
  pure def initial(lane: str): S = { lane: lane, f: FOLD0, r: REVIEW0, g: GATE0, a: ADMIT0 }
  pure def laneEvents(lane: str): Set[Ev] =
    if (lane == "fold") FOLD_EVENTS else if (lane == "review") REVIEW_EVENTS else if (lane == "gate") GATE_EVENTS else ADMIT_EVENTS
  pure def canTake(s: S, e: Ev): bool =
    if (e.k == "idle") true
    else if (not(laneEvents(s.lane).contains(e))) false
    else if (s.lane == "fold") foldEnabled(s.f, e)
    else if (s.lane == "review") reviewEnabled(s.r, e)
    else if (s.lane == "gate") gateEnabled(s.g, e)
    else admitEnabled(s.a, e)
  pure def effect(s: S, e: Ev): S =
    if (e.k == "idle") s
    else if (s.lane == "fold") { ...s, f: foldStep(s.f, e) }
    else if (s.lane == "review") { ...s, r: reviewStep(s.r, e) }
    else if (s.lane == "gate") { ...s, g: gateStep(s.g, e) }
    else { ...s, a: admitStep(s.a, e) }

  // ---------------------------------------------------------------------------------------------
  // The monitors. Each reads the state before an event, the event and the state after it, from the
  // requirements' own terms.
  // ---------------------------------------------------------------------------------------------
  pure def ciPart(pr: PR): (Judgement, List[Settlement]) = ({ ...judgementOf(pr), moves: [], mergeable: "", mergeState: "",
    stateReadAt: 0, stateHead: "", requested: 0, headChecks: "", nullReads: 0, nullSince: 0, evidenceAt: 0 }, pr.settledHeads)
  pure def foldMonitor(a: FoldLane, e: Ev, b: FoldLane): Set[str] = {
    val ref = if (isOpen(b.pr.hrun)) b.pr else pushesFirst(b.log)
    val moved = a.pr.head != a.follow.seenHead or a.pr.headUpdatedAt != a.follow.seenAt
    val due = a.pr.early.select(x => x.head == b.pr.head)
    val arrived = b.pr.head != a.pr.head
    val read = if (e.k == "read") READS[e.i] else READS[0]
    val readApplies = e.k == "read" and read.head == a.pr.head and not(read.at != 0 and read.at < a.pr.stateReadAt)
    val rh = runOf(b.pr.hrun)
    Set(
      { rule: "theSettlementThatStandsIsThePushesFirstOne", ok: isOpen(b.pr.hrun) or isOpen(ref.hrun) or ciPart(b.pr) == ciPart(ref) },
      { rule: "aReopenThatNamesNoHeadMovesNone", ok: not(e.k == "reopen" and REOPENS[e.i] == "")
        or (b.pr.head == a.pr.head and b.pr.checkedHead == "" and not(b.pr.runsSet) and b.pr.generation == 0) },
      { rule: "anEarlySettlementIsAppliedAtItsHead", ok: (not(e.k == "settle" and SETTLES[e.i].head != b.pr.head)
          or b.pr.early.foldl(false, (k, x) => k or sameSettlement(x, SETTLES[e.i])))
        and b.pr.early.foldl(true, (k, x) => k and x.head != b.pr.head)
        and (not(arrived and due.length() > 0 and fenceEntry(b.pr) != fenceEntry(a.pr) and b.pr.checkedHead == b.pr.head
            and a.released and e.k != "settle") or (b.wakes == cap(a.wakes + 1, 3) and not(b.released))) },
      { rule: "aWebhookHeadIsNotUndone", ok: not((e.k == "follow-push" or e.k == "follow-sync") and moved) or b.pr == a.pr },
      { rule: "theMergeStateNamesItsReadAndHead", ok: (b.pr.mergeState == "" or b.pr.stateHead == b.pr.head)
        and (not(arrived) or (b.pr.mergeState == "" and b.pr.stateReadAt == 0 and b.pr.stateHead == ""))
        and (not(e.k == "read") or (if (readApplies) b.pr.mergeState == read.state and b.pr.stateHead == read.head
          and b.pr.stateReadAt == (if (read.at != 0) read.at else a.pr.stateReadAt) else b.pr == a.pr)) },
      { rule: "theHistoriesKeepTheirBounds", ok: b.pr.moves.length() <= MOVES
        and b.pr.moves.foldl(true, (k, m) => k and m.repeats.length() <= WAITING)
        and rh.steps.length() <= RUN_STEPS and rh.names.length() <= MOVES
        and b.pr.settledHeads.length() <= SETTLED and b.pr.early.length() <= HORIZON
        and b.pr.pushes.foldl(true, (ok, p) => ok and b.pr.pushes.select(q => sameKey(p, q)).length() <= WAITING + 1)
        and (e.k != "push" or b.pr.pushes.foldl(Set(), (ks, p) => ks.union(Set((p.before, p.sha))))
          .exclude(onPathFrom(b.pr.pushes, b.pr.head)).size() <= WAITING) }
    ).filter(x => not(x.ok)).map(x => x.rule)
  }
  // R2's rule written apart: the newest deciding review above ReviewSeen by (time, id) that the
  // review App's reviewer session wrote for this head and entry; a listed person's review never.
  pure def expectedPick(r: ReviewLane): int = {
    val ok = r.reviews.select(g => deciding(g.state) and orderAfter(g.at, g.id, r.seenAt, r.seenId)
      and g.author == "own" and g.footerHead == r.pr.head and g.footerEntry == r.row.entry)
    ok.foldl(0, (best, g) => if (best == 0) g.id else if (orderAfter(g.at, g.id, reviewOf(r, best).at, best)) g.id else best)
  }
  pure def expectedAside(r: ReviewLane): List[int] = {
    val aside = r.reviews.select(g => deciding(g.state) and orderAfter(g.at, g.id, r.seenAt, r.seenId)
      and not(g.author == "own" and g.footerHead == r.pr.head and g.footerEntry == r.row.entry))
    val byNewest = range(0, aside.length()).foldl([], (acc, k) => {
      val left = aside.select(g => not(acc.foldl(false, (b, i) => b or i == g.id)))
      if (left.length() == 0) acc
      else acc.append(left.foldl(left[0], (w, g) => if (orderAfter(g.at, g.id, w.at, w.id)) g else w).id)
    })
    if (byNewest.length() > 3) byNewest.slice(0, 3) else byNewest
  }
  pure def newestOf(r: ReviewLane, who: str): Login = {
    val mine = r.reviews.select(g => (if (g.author == "own" or g.author == "other") "app" else g.author) == who)
    val w = mine.foldl(mine[0], (best, g) => if (orderAfter(g.at, g.id, best.at, best.id)) g else best)
    { author: who, state: w.state, commit: w.commit, atHead: w.commit == r.pr.head }
  }
  pure def readsList(e: Ev): bool = Set("pass", "reread", "owed-read", "complete").contains(e.k)
  pure def newNotice(a: ReviewLane, b: ReviewLane, cause: str): bool =
    b.notices.select(n => n.cause == cause).length() > a.notices.select(n => n.cause == cause).length()
  pure def reviewMonitor(a: ReviewLane, e: Ev, b: ReviewLane): Set[str] = {
    val g = if (e.k == "deliver") reviewOf(a, e.i + 1) else reviewOf(a, 1)
    val ownCounts = e.k == "deliver" and hasReview(a, e.i + 1) and deciding(g.state) and g.author == "own"
      and g.footerHead == a.pr.head and g.footerEntry == a.row.entry and orderAfter(g.at, g.id, a.seenAt, a.seenId)
      and not(a.applied.contains(("webhook", e.i + 1)))
    val completing = e.k == "complete" and not(a.lingering) and not(a.row.completed) and a.phase == "reviewing"
    val readOk = completing and a.prState == "open" and not(a.readFails) and a.clock >= a.limitedUntil
    val toAccepting = a.phase == "reviewing" and b.phase == "accepting"
    val earlier = e.k == "deliver" and hasReview(a, e.i + 1) and deciding(g.state)
      and (if (g.author == "own" or g.author == "other") g.footerEntry != a.row.entry else g.at < a.row.raisedAt - SKEW)
    val listRead = readsList(e) and a.clock >= a.limitedUntil and (e.k != "complete" or readOk)
    Set(
      { rule: "aDecidingReviewIsCountedAtCompletion", ok: not(readOk and expectedPick(a) != 0)
        or (b.acted.contains(expectedPick(a)) and not(newNotice(a, b, "undecided"))) },
      { rule: "aReviewIsJudgedOneWay", ok: not(readsList(e)) or b.applies.length() == a.applies.length()
        or b.applies[b.applies.length() - 1] == expectedPick(a) },
      { rule: "aReviewActsOnce", ok: b.actedNow.forall(i => not(a.acted.contains(i))) },
      { rule: "aStuckNoticeNamesTheReviewsSetAside", ok: not(readOk and newNotice(a, b, "undecided"))
        or b.notices[b.notices.length() - 1].named == expectedAside(a) },
      { rule: "aFailedReadKeepsTheCompletion", ok: not(completing and a.readFails) or b.row.completed },
      { rule: "aLateRequestForChangesEndsTheRound", ok: not(ownCounts and g.state == "CHANGES_REQUESTED" and a.phase == "reviewing"
          and a.row.completed and g.at <= a.row.completedAt and not(a.lingering))
        or (b.phase == "implementing" and b.rounds == cap(a.rounds + 1, 3) and not(newNotice(a, b, "undecided"))) },
      { rule: "anUndecidedRoundIsReadAgain", ok: not(b.phase == "reviewing" and b.row.completed and b.row.dstate == "" and b.prState == "open")
        or (b.rereadDue != 0 and b.rereadDue <= b.clock + REREAD) },
      { rule: "aLingeringMemberMovesNothing", ok: not(a.lingering) or (b.phase == a.phase and b.row.completed == a.row.completed) },
      { rule: "aMergeTheReadFindsIsRecorded", ok: not(e.k == "ready" and a.base == DEFAULT_BASE and a.ghMerged and a.ghBase == DEFAULT_BASE
          and a.phase == "merging" and a.prState == "open") or (b.prState == "merged" and b.phase == "done") },
      { rule: "anUnknownMergeabilityIsReadAgain", ok: not((not(a.lingering) and Set("impl-handoff", "test-handoff", "readmit").contains(e.k))
          or e.k == "ladder-read" or (e.k == "complete" and completing)) or (b.ladder == (a.ghState == "unknown")) },
      { rule: "anUnconfirmedEventMovesNothing", ok: not((e.k == "deliver" and not(hasReview(a, e.i + 1))) or (e.k == "merged-event" and not(a.ghMerged)))
        or ({ ...b, applied: a.applied, actedNow: a.actedNow } == a) },
      { rule: "theRecordShowsEachLoginsNewestReview", ok: not(listRead) or a.reviews.length() == 0
        or Set("app", "writer", "stranger").forall(who => a.reviews.select(x => (if (isApp(x)) "app" else x.author) == who).length() == 0
          or b.logins.select(l => l.author == who) == [newestOf(a, who)]) },
      { rule: "aBasePushReadsTwiceInEveryConflictPhase", ok: (not(e.k == "base-push" and a.prState == "open"
          and Set("testing", "reviewing", "accepting", "retro", "merging").contains(a.phase)) or b.baseReads == 2)
        and (not(e.k == "base-read" and a.baseReads == 2) or b.baseReads == 1)
        and (not(e.k == "merge-read" and Set("accepting", "retro", "merging").contains(a.phase)) or b.phase == a.phase) },
      { rule: "aPushToAnIssueBranchIsABasePush", ok: e.k != "issue-branch-push" or (b.stackedMoved and b.stackedAsked) },
      { rule: "anApprovalEndsTheRoundOnlyAfterTheCompletion", ok: not(toAccepting) or b.row.completed },
      { rule: "aReviewDecidesOnlyItsRound", ok: not(earlier) or (b.row == a.row and b.phase == a.phase and b.seenId == a.seenId) },
      { rule: "aRateLimitedReadIsMadeAgain", ok: not(b.refusedRead) or b.clock < b.limitedUntil or b.owedRead },
      { rule: "aCompletionAfterItsOwnReviewIsRecorded", ok: not(e.k == "complete" and a.phase == "implementing" and a.row.ownMoved
          and not(a.row.completed) and not(a.lingering)) or (b.row.completed and b.phase == a.phase) },
      { rule: "aMergedRoundWaitsForNoReview", ok: b.lingering or not(b.phase == "reviewing" and b.row.completed and mergedHere(b)) },
      { rule: "anUnmergeableNoticeWaitsForASecondRead", ok: not(newNotice(a, b, "merge-state"))
        or (a.unmergeable.head == b.pr.head and b.clock - a.unmergeable.at >= SECOND_READ) },
      { rule: "aMoveToAcceptingTellsTheArchitect", ok: not(toAccepting) or newNotice(a, b, "accepting") },
      { rule: "onlyAMergeIntoTheDefaultBranchCloses", ok: (b.phase != "done" or b.mergedBase == DEFAULT_BASE)
        and (not(e.k == "ready" and a.base != DEFAULT_BASE) or (b.readyRefused and b.phase == a.phase)) },
      { rule: "anAggregateOnlySettlementSaysSo", ok: e.k != "settle" or b.aggregateFirst == (b.settledTold
        and b.pr.runs.select(x => x.head == b.pr.head and x.conclusion != "skipped").length() == 1
        and b.pr.runs.select(x => x.head == b.pr.head and x.conclusion == "skipped").length() > 0) },
      { rule: "noMergeAskWhileCIRuns", ok: not(b.asks > a.asks and a.ciRunning and Set("testing", "reviewing").contains(a.phase))
        or (e.k == "tick" and b.released2h) }
    ).filter(x => not(x.ok)).map(x => x.rule)
  }
  pure def gateMonitor(a: GateLane, e: Ev, b: GateLane): Set[str] = {
    val newTasks = b.queued
    Set(
      { rule: "aChangesRequestStartsTheArchitect", ok: e.k != "changes" or superseded(b, a.latest, a.seq)
        or b.tasks.foldl(false, (k, t) => k or (t.kind == "changes" and t.version == a.latest and t.seq == a.seq
          and t.reason == (if (e.i == 0) "revise" else "another reason"))) },
      { rule: "anOffGateStaysOpenAtItsVersion", ok: not(e.k == "register" and a.gated)
        or (if (e.i + 1 == a.approved and a.approvedMark == 0) gateOpen(b) else if (e.i + 1 > a.latest) not(gateOpen(b)) else true) },
      { rule: "anAnswerIsToldOnce", ok: newTasks.foldl(true, (ok, t) => ok and (t.kind != "resume" or (not(a.handed.contains(t.seq)) and t.seq > a.declaredSeq
        and a.answers.foldl(false, (k, x) => k or (x.seq == t.seq and x.version == t.version and x.reason == t.reason))
        and not(a.taken.foldl(false, (k, x) => k or (x.kind == "resume" and x.seq == t.seq)))))) },
      { rule: "aSupersededChangesRequestIsNotTold", ok: newTasks.foldl(true, (ok, t) => ok and (t.kind != "changes" or not(superseded(a, t.version, t.seq)))) }
    ).filter(x => not(x.ok)).map(x => x.rule)
  }
  pure def admitMonitor(a: AdmitLane, e: Ev, b: AdmitLane): Set[str] = {
    val passed = b.passes > a.passes
    Set(
      { rule: "aRootWithDoneBlockersStarts", ok: not(passed and not(a.holdOn) and not(a.started) and b.xDone and b.yDone) or (b.started and not(b.blocked)) },
      { rule: "aWaitIsLoggedOncePerChange", ok: (b.logs == a.logs or (passed and not(a.holdOn) and b.loggedWait != a.loggedWait))
        and (not(passed and not(a.holdOn) and not(a.started) and b.loggedWait != a.loggedWait) or b.logs > a.logs) },
      { rule: "aCatchUpRunsOnePass", ok: not(a.catchUp and e.k == "catch-up-event") or b.passes == a.passes },
      { rule: "aMemberDispatchMovedLeavesItsTree", ok: not(e.k == "todo" and a.mParent != "T")
        or (b.mTree != "T" and not(b.beneath) and (if (a.mLabelled) b.mTree == "M" else b.mPhase == "done")) },
      { rule: "aFactThatWritesNothingRunsNoPass", ok: e.k != "fact-noop" or b.passes == a.passes },
      { rule: "aTreeWithALiveMemberIsNotRetired", ok: (not(e.k == "close" and b.retired and not(a.retired)) or not(a.wLive))
        and (not(b.released) or b.retired) and (e.k != "close" or b.released == a.released) }
    ).filter(x => not(x.ok)).map(x => x.rule)
  }
  pure def monitor(a: S, e: Ev, b: S): Set[str] =
    if (e.k == "idle") Set()
    else if (a.lane == "fold") foldMonitor(a.f, e, b.f)
    else if (a.lane == "review") reviewMonitor(a.r, e, b.r)
    else if (a.lane == "gate") gateMonitor(a.g, e, b.g)
    else admitMonitor(a.a, e, b.a)

  var s: S
  var broken: Set[str]
  var last: Ev
  var scenario: int
  var pc: int
  action reset(which: int, lane: str): bool = all { s' = initial(lane), broken' = Set(), last' = ev("init", 0), scenario' = which, pc' = 0 }
  action take(e: Ev): bool = {
    val after = effect(s, e)
    all {
      canTake(s, e),
      s' = after,
      broken' = broken.union(monitor(s, e, after)),
      last' = e,
      scenario' = scenario,
      pc' = cap(pc + 1, HORIZON),
    }
  }
}
