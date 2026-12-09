// classify's fold of a pull request's pushes, heads, reopens and CI settlements, whole: each pure
// function below states the Go function of the same name (classify/run.go, decisions.go,
// settlement.go, attempts.go) branch by branch, with every field of the record it reads and
// writes: the CI fence (F), the merge evidence (E), the judgement a head run replays (J = the head,
// F, the moves, E) and the histories (H: pushes, moves with their repeats, the head run with its
// anchor, pushes, named moves, clock, remembered fences and steps, and the remembered fences of the
// settled heads). Two rules of later parts are stated here because the replay meets them where the
// fold does: the settlement kept until its head arrives (p5c, INFRA-5221 R3, `early`), and the head
// a merge-state read was made at (p5c, INFRA-5221 R5, `stateHead`). The README maps each function to
// its Go symbol and says what the model leaves out.
module prfold_fold {
  // Production history bounds: maxMoves 32, maxWaitingPushes/maxRepeats 16, maxCopies 17,
  // maxRunSteps 32 and maxSettledHeads 16. Both depths keep these values.
  const MOVES: int
  const WAITING: int
  const RUN_STEPS: int
  const SETTLED: int
  // The planted fault: each patch under faults/ sets this to one name, which changes one decision
  // of the fold or of the protocol and never a monitor.
  pure val FAULT = ""

  // GitHub's deletion of the branch (record.NoCommit).
  pure val NO_COMMIT = "deleted"
  // The check names and commit-status contexts a settlement can carry, in Go's string order, so
  // the fence's sort by name (mergeAttemptSets) and the statuses' sort by context are this order.
  pure val CHECK_NAMES = ["A", "B", "C"]
  pure val CONTEXTS = ["S", "T"]

  type Push = { before: str, sha: str, app: bool, sender: str }
  type PushOpt = NoPush | SomePush(Push)
  type Move = { before: str, sha: str, pushed: bool, repeats: List[Push] }
  type Named = { before: str, sha: str, sender: str, at: int }
  type Run = { name: str, id: int, head: str, conclusion: str, word: str }
  type Status = { context: str, state: str, createdAt: int, head: str }
  // record.Settlement and classify.SettlementCandidate: runsSet false is a nil CheckRuns, a fence
  // never settled, apart from an empty list.
  type Settlement = { head: str, runsSet: bool, runs: List[Run], generation: int, snapshot: str,
    failing: List[str], cancelled: List[str], statuses: List[Status] }
  // record.Judgement, the part of the record a head run replays, with p5c's kept settlements.
  type Judgement = { head: str, checkedHead: str, runsSet: bool, runs: List[Run], generation: int, snapshot: str,
    failing: List[str], cancelled: List[str], statuses: List[Status], moves: List[Move], early: List[Settlement],
    mergeable: str, mergeState: str, stateReadAt: int, stateHead: str, requested: int, headChecks: str,
    nullReads: int, nullSince: int, evidenceAt: int }
  // record.RunStep: a head (kind "head"), a settlement, or a reopen.
  type Step = { kind: str, head: str, before: str, sender: str, at: int, settlement: Settlement }
  type HeadRun = { anchor: Judgement, pushes: List[Push], names: List[Named], since: int,
    settled: List[Settlement], steps: List[Step] }
  type RunOpt = NoRun | Open(HeadRun)
  // record.PullRequest's fold fields: J, the pushes, GitHub's clock of the head, the head run and
  // the remembered fences. `requested` -1 is a nil ReviewsRequested.
  type PR = { head: str, checkedHead: str, runsSet: bool, runs: List[Run], generation: int, snapshot: str,
    failing: List[str], cancelled: List[str], statuses: List[Status], moves: List[Move], early: List[Settlement],
    mergeable: str, mergeState: str, stateReadAt: int, stateHead: str, requested: int, headChecks: str,
    nullReads: int, nullSince: int, evidenceAt: int,
    pushes: List[Push], headUpdatedAt: int, hrun: RunOpt, settledHeads: List[Settlement] }
  type Arrival = { before: str, sender: str, at: int, since: int }
  type Read = { pushes: List[Push], path: bool, waits: bool, names: List[Named] }
  type Advanced = { pr: PR, chained: bool, names: List[Named] }
  type Settled = { pr: PR, changed: bool }

  pure val NO_SETTLEMENT: Settlement = { head: "", runsSet: false, runs: [], generation: 0, snapshot: "",
    failing: [], cancelled: [], statuses: [] }
  pure def emptyPR(tip: str, clock: int): PR = { head: tip, checkedHead: "", runsSet: false, runs: [], generation: 0,
    snapshot: "", failing: [], cancelled: [], statuses: [], moves: [], early: [],
    mergeable: "", mergeState: "", stateReadAt: 0, stateHead: "", requested: -1, headChecks: "",
    nullReads: 0, nullSince: 0, evidenceAt: 0, pushes: [], headUpdatedAt: clock, hrun: NoRun, settledHeads: [] }
  pure def isOpen(r: RunOpt): bool = match r { | NoRun => false | Open(_) => true }
  pure def runOf(r: RunOpt): HeadRun = match r {
    | NoRun => { anchor: judgementOf(emptyPR("", 0)), pushes: [], names: [], since: 0, settled: [], steps: [] }
    | Open(h) => h }

  // Small list helpers.
  pure def removeAt(l: List[Push], k: int): List[Push] = l.slice(0, k).concat(l.slice(k + 1, l.length()))
  pure def sameKey(a: Push, b: Push): bool = a.before == b.before and a.sha == b.sha
  pure def hasStr(l: List[str], x: str): bool = l.foldl(false, (acc, y) => acc or y == x)

  // moveIndex, indexOf.
  pure def moveIndex(moves: List[Move], before: str, sha: str): int =
    range(0, moves.length()).foldl(-1, (acc, i) => if (acc < 0 and moves[i].before == before and moves[i].sha == sha) i else acc)
  pure def indexOf(pushes: List[Push], p: Push): int =
    range(0, pushes.length()).foldl(-1, (acc, i) => if (acc < 0 and pushes[i] == p) i else acc)

  // pushedMoves: a move of the push's two heads made before its push was recorded takes it as that
  // push; one already pushed queues it as its newest repeat, past maxRepeats letting the oldest go.
  pure def pushedMoves(moves: List[Move], push: Push): { moves: List[Move], gone: PushOpt } = {
    val i = moveIndex(moves, push.before, push.sha)
    if (i < 0) { moves: moves, gone: NoPush }
    else if (not(moves[i].pushed)) { moves: moves.replaceAt(i, { ...moves[i], pushed: true }), gone: NoPush }
    else {
      val repeats = moves[i].repeats.append(push)
      if (repeats.length() > WAITING and FAULT != "repeats-unbounded")
        { moves: moves.replaceAt(i, { ...moves[i], repeats: repeats.slice(1, repeats.length()) }), gone: SomePush(repeats[0]) }
      else { moves: moves.replaceAt(i, { ...moves[i], repeats: repeats }), gone: NoPush }
    }
  }

  // unspentPushes: every push whose own move the record has not made; with arrival, a push that
  // named no head it replaced goes too.
  pure def madeMove(moves: List[Move], p: Push): bool = moveIndex(moves, p.before, p.sha) >= 0
  pure def unspentPushes(pushes: List[Push], moves: List[Move], arrival: bool): List[Push] =
    pushes.select(p => not((p.before == "" and arrival) or madeMove(moves, p)))

  // chainOf: the pushes of the shortest chain from `from` to `to`, oldest first, found breadth
  // first from `to` in the order of the pushes; empty (Go's nil) when none leads there.
  pure def chainOf(pushes: List[Push], from: str, target: str): List[Push] =
    if (from == "" or from == target) []
    else {
      val start = { queue: [{ head: target, via: List() }], reached: Set(target), found: List(), done: false }
      range(0, pushes.length() + 1).foldl(start, (st, _) =>
        if (st.done or st.queue.length() == 0) st
        else {
          val current = st.queue[0]
          pushes.foldl({ ...st, queue: st.queue.slice(1, st.queue.length()) }, (s2, p) =>
            if (s2.done or p.sha != current.head or p.before == "" or s2.reached.contains(p.before)) s2
            else {
              val via = [p].concat(current.via)
              if (p.before == from) { ...s2, found: via, done: true }
              else { ...s2, reached: s2.reached.union(Set(p.before)), queue: s2.queue.append({ head: p.before, via: via }) }
            })
        }).found
    }

  // pathFrom: the indices of the pushes on the path forward from head (with unplaced, a push that
  // named no head it replaced too); onPathFrom their identities.
  pure def pathFrom(pushes: List[Push], tip: str, unplaced: bool): Set[int] = {
    val n = pushes.length()
    range(0, n + 1).foldl({ inc: Set(), reached: Set(tip) }, (st, _) =>
      range(0, n).foldl(st, (s2, i) =>
        if (not(s2.inc.contains(i)) and ((unplaced and pushes[i].before == "") or s2.reached.contains(pushes[i].before)))
          { inc: s2.inc.union(Set(i)), reached: s2.reached.union(Set(pushes[i].sha)) }
        else s2)).inc
  }
  pure def onPathFrom(pushes: List[Push], tip: str): Set[(str, str)] =
    pathFrom(pushes, tip, false).map(i => (pushes[i].before, pushes[i].sha))

  // newestOfEachMove, oldestOfEachMove, newestOfEachName.
  pure def newestOfEachMove(pushes: List[Push]): List[Push] =
    range(0, pushes.length()).foldl([], (acc, i) =>
      if (range(i + 1, pushes.length()).foldl(false, (b, j) => b or sameKey(pushes[j], pushes[i]))) acc else acc.append(pushes[i]))
  pure def oldestOfEachMove(pushes: List[Push]): List[Push] =
    range(0, pushes.length()).foldl([], (acc, i) =>
      if (range(0, i).foldl(false, (b, j) => b or sameKey(pushes[j], pushes[i]))) acc else acc.append(pushes[i]))
  pure def nameWinner(names: List[Named], before: str, sha: str): int =
    range(0, names.length()).foldl(-1, (w, j) =>
      if (names[j].before == before and names[j].sha == sha and (w < 0 or not(names[w].at > names[j].at))) j else w)
  pure def newestOfEachName(names: List[Named]): List[Named] =
    range(0, names.length()).foldl([], (acc, i) =>
      if (nameWinner(names, names[i].before, names[i].sha) == i) acc.append(names[i]) else acc)
  pure def sameName(a: Named, b: Named): bool = a.before == b.before and a.sha == b.sha and a.sender == b.sender and a.at == b.at
  pure def namedAlready(names: List[Named], named: Named): bool = names.foldl(false, (acc, n) => acc or sameName(n, named))

  // pushOf: the oldest waiting push of the move by sender (a push naming no sender is anyone's),
  // else the oldest such repeat of the move.
  pure def pushOf(pr: PR, before: str, tip: str, sender: str): PushOpt = {
    def by(p) = p.before == before and p.sha == tip and (p.sender == sender or p.sender == "")
    val waiting = pr.pushes.foldl(NoPush, (acc, p) => match acc { | NoPush => if (by(p)) SomePush(p) else NoPush | SomePush(q) => SomePush(q) })
    match waiting {
      | SomePush(p) => SomePush(p)
      | NoPush => {
        val i = moveIndex(pr.moves, before, tip)
        if (i < 0) NoPush
        else pr.moves[i].repeats.foldl(NoPush, (acc, p) => match acc { | NoPush => if (by(p)) SomePush(p) else NoPush | SomePush(q) => SomePush(q) })
      }
    }
  }
  pure def isSome(o: PushOpt): bool = match o { | NoPush => false | SomePush(_) => true }
  pure def got(o: PushOpt): Push = match o { | NoPush => { before: "", sha: "", app: false, sender: "" } | SomePush(p) => p }

  // provisional: one push of each two heads recorded, waiting or a repeat - own for its move, the
  // push a seen named move took, else the newest recorded.
  pure def provisional(pr: PR, seen: List[Named], own: PushOpt): List[Push] = {
    val everyPush = pr.pushes.concat(pr.moves.foldl([], (acc, m) => acc.concat(m.repeats)))
    val named = newestOfEachName(seen).foldl([], (acc, n) => {
      val p = pushOf(pr, n.before, n.sha, n.sender)
      if (isSome(p)) acc.append(got(p)) else acc
    })
    def pick(p) =
      if (isSome(own) and sameKey(got(own), p)) got(own)
      else {
        val fromNamed = named.foldl(NoPush, (acc, q) => if (sameKey(q, p)) SomePush(q) else acc)
        if (isSome(fromNamed)) got(fromNamed) else everyPush.foldl(p, (acc, q) => if (sameKey(q, p)) q else acc)
      }
    newestOfEachMove(everyPush).foldl([], (acc, p) => acc.append(pick(p)))
  }

  // beforeChain: the oldest push of each two heads, and, when no chain of them leads to head, a
  // chain through before that takes the oldest repeat of each move.
  pure def beforeChain(pr: PR, before: str, tip: str): List[Push] = {
    val pushes = oldestOfEachMove(pr.pushes)
    if (pr.head == "" or chainOf(pushes, pr.head, tip).length() > 0) pushes
    else {
      val withRepeats = pr.moves.foldl(pushes, (acc, m) => if (m.repeats.length() > 0) acc.append(m.repeats[0]) else acc)
      if (withRepeats.length() == pushes.length()) pushes
      else {
        val first = if (before != pr.head) chainOf(withRepeats, pr.head, before) else []
        if (before != pr.head and first.length() == 0) pushes
        else {
          val second = chainOf(withRepeats, before, tip)
          if (second.length() == 0) pushes else first.concat(second)
        }
      }
    }
  }

  // withoutLoops: the path with each loop erased, a move back to `from` at its end kept.
  pure def mapGet(m: List[(str, int)], k: str): int = m.foldl(-1, (acc, e) => if (acc < 0 and e._1 == k) e._2 else acc)
  pure def mapDel(m: List[(str, int)], k: str): List[(str, int)] = m.select(e => e._1 != k)
  pure def mapPut(m: List[(str, int)], k: str, v: int): List[(str, int)] = mapDel(m, k).append((k, v))
  pure def withoutLoops(from: str, path: List[Push]): List[Push] =
    range(0, path.length()).foldl({ kept: List(), reached: [(from, 0)] }, (st, i) => {
      val p = path[i]
      val k = mapGet(st.reached, p.sha)
      if (k >= 0 and (i < path.length() - 1 or p.sha != from)) {
        val cut = st.kept.slice(k, st.kept.length()).foldl(st.reached, (m, q) => mapDel(m, q.sha))
        { kept: st.kept.slice(0, k), reached: mapPut(cut, p.sha, k) }
      } else { kept: st.kept.append(p), reached: mapPut(st.reached, p.sha, st.kept.length() + 1) }
    }).kept

  // gapPath: the skipped moves from `from` to before, in GitHub's clock order, ties within one
  // second tried in every order that leads. Of the paths that lead, the one taking the fewest
  // optional moves, which must be the only one; a move of unknown clock makes it the shortest chain
  // of the newest of each two heads. (Go also gives up past maxTiedOrders, 4096 tries, which no
  // horizon of this model reaches: the README names it.)
  type Cand = { named: Named, optional: bool }
  type Partial = { at: str, acc: List[Named], opt: int }
  pure def groupOutcomes(group: List[Cand], start: Partial): Set[Partial] = {
    val first = Set({ at: start.at, acc: start.acc, opt: start.opt, left: group.indices() })
    range(0, group.length() + 1).foldl({ level: first, out: Set() }, (st, _) => {
      val stops = st.level.filter(x => x.left.forall(c => group[c].optional)).map(x => { at: x.at, acc: x.acc, opt: x.opt })
      val deeper = st.level.fold(Set(), (acc, x) => acc.union(x.left.filter(c => group[c].named.before == x.at).map(c =>
        { at: group[c].named.sha, acc: x.acc.append(group[c].named), opt: x.opt + (if (group[c].optional) 1 else 0), left: x.left.exclude(Set(c)) })))
      { level: deeper, out: st.out.union(stops) }
    }).out
  }
  pure def gapPath(required: List[Named], optional: List[Named], from: str, before: str): { ok: bool, path: List[Named] } = {
    val allNamed = required.concat(optional)
    if (allNamed.foldl(false, (b, n) => b or n.at == 0)) {
      val newest = newestOfEachName(allNamed)
      val named = newest.foldl([], (acc, m) => acc.append({ before: m.before, sha: m.sha, app: false, sender: "" }))
      val chain = chainOf(named, from, before)
      val path = chain.foldl([], (acc, p) => acc.append(newest.foldl(newest[0], (w, m) => if (m.before == p.before and m.sha == p.sha) m else w)))
      { ok: chain.length() > 0 or from == before, path: path }
    } else {
      val cands = range(0, allNamed.length()).foldl([], (acc, i) => acc.append({ named: allNamed[i], optional: i >= required.length() }))
      val top = cands.foldl(0, (m, c) => if (c.named.at > m) c.named.at else m)
      val groups = range(0, top + 1).foldl([], (acc, t) => {
        val g = cands.select(c => c.named.at == t)
        if (g.length() > 0) acc.append(g) else acc
      })
      val ends = groups.foldl(Set({ at: from, acc: List(), opt: 0 }), (frontier, g) =>
        frontier.fold(Set(), (acc, x) => acc.union(groupOutcomes(g, x))))
      val led = ends.filter(x => x.at == before)
      if (led.size() == 0) { ok: false, path: [] }
      else {
        val least = led.fold(1000, (m, x) => if (x.opt < m) x.opt else m)
        val best = led.filter(x => x.opt == least)
        if (best.size() != 1) { ok: false, path: [] }
        else { ok: true, path: best.fold(List(), (acc, x) => x.acc) }
      }
    }
  }

  // inWindow, LateLifecycle, LatestClock, MovesBy. Clocks are whole seconds; 0 is unknown.
  pure def inWindow(named: Named, start: str, since: int): bool =
    if (named.at == 0 or since == 0) true else named.at >= since and not(named.at == since and named.sha == start)
  pure def LateLifecycle(observed: int, applied: int): bool = observed != 0 and applied != 0 and observed < applied
  pure def LatestClock(applied: int, observed: int): int = if (observed > applied) observed else applied
  pure def MovesBy(pr: PR, tip: str): bool = tip != "" and tip != pr.head

  // arrivalPushes: what an arrival is judged with, whether it waits, and the named moves it leaves.
  pure def arrivalPushes(pr: PR, arrival: Arrival, tip: str, names: List[Named]): Read = {
    val before = arrival.before
    if (before == "") { pushes: newestOfEachMove(pr.pushes), path: false, waits: false, names: names }
    else if (arrival.sender == "" or pr.head == "") { pushes: beforeChain(pr, before, tip), path: false, waits: false, names: names }
    else {
      def later(n) = arrival.at != 0 and n.at != 0 and n.at > arrival.at
      val required = names.select(n => not(later(n) or not(inWindow(n, pr.head, arrival.since)))
        and not(n.at != 0 and (n.at == arrival.at or n.at == arrival.since)))
      val optional = names.select(n => not(later(n) or not(inWindow(n, pr.head, arrival.since)))
        and n.at != 0 and (n.at == arrival.at or n.at == arrival.since))
      val seen = required.concat(optional)
      val own = pushOf(pr, before, tip, arrival.sender)
      def waiting(o) = { pushes: provisional(pr, seen, o), path: false, waits: true, names: names }
      if (not(isSome(own))) waiting(NoPush)
      else {
        val gp = gapPath(required, optional, pr.head, before)
        if (not(gp.ok)) waiting(own)
        else {
          val gap = gp.path.foldl({ ok: true, pushes: List() }, (acc, n) => {
            val p = pushOf(pr, n.before, n.sha, n.sender)
            if (not(acc.ok) or not(isSome(p))) { ok: false, pushes: acc.pushes } else { ok: true, pushes: acc.pushes.append(got(p)) }
          })
          if (not(gap.ok)) waiting(own)
          else {
            val left = names.select(n => later(n) or (arrival.at != 0 and n.at == arrival.at and not(namedAlready(gp.path, n))))
            { pushes: withoutLoops(pr.head, gap.pushes.append(got(own))), path: true, waits: false, names: left }
          }
        }
      }
    }
  }
  pure def chained(read: Read, previous: str, tip: str): bool = read.path or chainOf(read.pushes, previous, tip).length() > 0

  // withoutCopies: pushes less gone, copy by copy.
  pure def withoutCopies(pushes: List[Push], gone: List[Push]): List[Push] =
    if (gone.length() == 0) pushes
    else pushes.foldl({ left: gone, kept: List() }, (st, p) => {
      val k = indexOf(st.left, p)
      if (k >= 0) { left: removeAt(st.left, k), kept: st.kept } else { left: st.left, kept: st.kept.append(p) }
    }).kept

  // madeMoves: moves with the move from previous to head and the chain's moves made, each pair of
  // heads once and the newest last, at most maxMoves; every later push of a move's two heads is
  // queued on it.
  pure def madeMoves(moves: List[Move], previous: str, tip: str, chain: List[Push], chainOk: bool, recorded: List[Push]): List[Move] = {
    val fromChain = chain.foldl([], (made, p) =>
      if (moveIndex(made, p.before, p.sha) < 0) made.append({ before: p.before, sha: p.sha, pushed: true, repeats: List() }) else made)
    val withLast = if (previous != "" and previous != tip and moveIndex(fromChain, previous, tip) < 0)
      fromChain.append({ before: previous, sha: tip, pushed: chainOk, repeats: List() }) else fromChain
    val made = withLast.foldl([], (acc, m) => {
      val earlier = moveIndex(moves, m.before, m.sha)
      if (earlier < 0 or moves[earlier].repeats.length() == 0) acc.append(m)
      else {
        val repeats = withoutCopies(moves[earlier].repeats, chain)
        acc.append(if (repeats.length() > 0) { ...m, repeats: repeats } else m)
      }
    })
    val joined = moves.select(m => moveIndex(made, m.before, m.sha) < 0).concat(made)
    val kept = if (joined.length() > MOVES and FAULT != "moves-unbounded") joined.slice(joined.length() - MOVES, joined.length()) else joined
    recorded.foldl({ taken: chain, kept: kept }, (st, p) => {
      val k = indexOf(st.taken, p)
      if (k >= 0) { taken: removeAt(st.taken, k), kept: st.kept }
      else if (moveIndex(st.kept, p.before, p.sha) >= 0) { taken: st.taken, kept: pushedMoves(st.kept, p).moves }
      else st
    }).kept
  }

  // The settlement half: CompareAttemptSets, mergeAttemptSets, stampedRuns, EffectiveOutcome,
  // concludedBy, statusNews, mergedStatuses, ClassifySettlement, ApplySettlement.
  pure def storedID(stored: List[Run], name: str): int = stored.foldl(-1, (acc, r) => if (r.name == name) r.id else acc)
  pure def CompareAttemptSets(stored: List[Run], incoming: List[Run]): str = {
    val hl = incoming.foldl({ higher: false, lower: false }, (acc, r) => {
      val s = storedID(stored, r.name)
      if (s < 0 or r.id > s) { ...acc, higher: true } else if (r.id < s) { ...acc, lower: true } else acc
    })
    if (hl.higher and hl.lower) "mixed" else if (hl.higher) "newer" else if (hl.lower) "older" else "equal"
  }
  pure def mergeAttemptSets(stored: List[Run], incoming: List[Run]): List[Run] =
    CHECK_NAMES.foldl([], (acc, name) => {
      val w = stored.concat(incoming).foldl({ found: false, best: { name: "", id: 0, head: "", conclusion: "", word: "" } }, (b, r) =>
        if (r.name == name and (not(b.found) or r.id >= b.best.id)) { found: true, best: r } else b)
      if (w.found) acc.append(w.best) else acc
    })
  pure def stampedRuns(c: Settlement): List[Run] =
    c.runs.foldl([], (acc, r) => acc.append({ ...r, head: c.head,
      conclusion: if (hasStr(c.failing, r.name)) "failed" else if (hasStr(c.cancelled, r.name)) "cancelled"
        else if (r.conclusion != "skipped") "succeeded" else "skipped" }))
  pure def EffectiveOutcome(pr: PR, c: Settlement): { failing: List[str], cancelled: List[str] } = {
    def reported(name) = c.runs.foldl(false, (b, r) => b or r.name == name) or hasStr(c.failing, name) or hasStr(c.cancelled, name)
    def kept(incoming, stored) = stored.foldl(incoming, (acc, n) => if (reported(n)) acc else acc.append(n))
    { failing: kept(c.failing, pr.failing), cancelled: kept(c.cancelled, pr.cancelled) }
  }
  pure def concludedBy(fence: List[Run], outcome: { failing: List[str], cancelled: List[str] }): { failing: List[str], cancelled: List[str] } = {
    def decided(name) = fence.foldl("", (acc, r) => if (r.name == name and r.conclusion != "") r.conclusion else acc)
    def names(listed, conclusion) = {
      val fromLists = listed.foldl([], (kept, n) =>
        if (decided(n) != "" and decided(n) != conclusion) kept else if (hasStr(kept, n)) kept else kept.append(n))
      fence.foldl(fromLists, (kept, r) => if (r.conclusion == conclusion and not(hasStr(kept, r.name))) kept.append(r.name) else kept)
    }
    { failing: names(outcome.failing, "failed"), cancelled: names(outcome.cancelled, "cancelled") }
  }
  pure def stamped(s: Status, tip: str): bool = s.head != "" and s.head == tip
  pure def keptAt(pr: PR, tip: str, context: str): { held: bool, status: Status } =
    pr.statuses.foldl({ held: false, status: { context: "", state: "", createdAt: 0, head: "" } }, (acc, s) =>
      if (stamped(s, tip) and s.context == context) { held: true, status: s } else acc)
  pure def statusNews(pr: PR, c: Settlement): bool =
    c.statuses.foldl(false, (b, s) => b or not(keptAt(pr, c.head, s.context).held) or s.createdAt > keptAt(pr, c.head, s.context).status.createdAt)
  pure def mergedStatuses(pr: PR, c: Settlement, classified: str): List[Status] =
    CONTEXTS.foldl([], (acc, ctx) => {
      val k = keptAt(pr, c.head, ctx)
      val incoming = c.statuses.foldl({ held: false, status: k.status }, (st, s) =>
        if (s.context != ctx) st
        else {
          val current = if (st.held) st.status else k.status
          val holds = st.held or k.held
          if (holds and (current.createdAt > s.createdAt or (classified == "statuses-only" and current.createdAt == s.createdAt))) st
          else { held: true, status: { ...s, head: c.head } }
        })
      if (incoming.held) acc.append(incoming.status) else if (k.held) acc.append(k.status) else acc
    })
  pure def ClassifySettlement(pr: PR, c: Settlement): str =
    if (not(pr.runsSet)) "newer"
    else {
      val order = CompareAttemptSets(pr.runs, c.runs)
      if (order == "newer" or order == "mixed" or (order == "equal" and c.generation > pr.generation)) "newer"
      else if (statusNews(pr, c)) "statuses-only"
      else if (order == "older" or c.generation < pr.generation) "stale"
      else if (c.snapshot == pr.snapshot) "duplicate"
      else "conflict"
    }
  pure def ApplySettlement(pr: PR, c: Settlement): Settled = {
    val classified = ClassifySettlement(pr, c)
    if (classified == "statuses-only" and c.head == pr.checkedHead)
      { pr: { ...pr, statuses: mergedStatuses(pr, c, "statuses-only") }, changed: true }
    else if (classified != "newer") { pr: pr, changed: false }
    else {
      val fence = mergeAttemptSets(pr.runs, stampedRuns(c))
      val outcome = concludedBy(fence, EffectiveOutcome(pr, c))
      val numbered = if (c.head == pr.checkedHead)
        { ...pr, generation: c.generation, snapshot: c.snapshot, statuses: mergedStatuses(pr, c, "newer") } else pr
      { pr: { ...numbered, runsSet: true, runs: fence, failing: outcome.failing, cancelled: outcome.cancelled }, changed: true }
    }
  }

  // SettlementFor, fenceEntry, withFence, rememberSettled.
  pure def fenceEntry(pr: PR): Settlement = { head: pr.checkedHead, runsSet: pr.runsSet, runs: pr.runs, generation: pr.generation,
    snapshot: pr.snapshot, failing: pr.failing, cancelled: pr.cancelled, statuses: pr.statuses }
  pure def withFence(pr: PR, e: Settlement): PR = { ...pr, checkedHead: e.head, failing: e.failing, cancelled: e.cancelled,
    runsSet: e.runsSet, runs: e.runs, statuses: e.statuses, generation: e.generation, snapshot: e.snapshot }
  pure def SettlementFor(pr: PR, c: Settlement): { pr: PR, stands: bool } =
    if (c.head != pr.head) { pr: pr, stands: false }
    else if (c.head == pr.checkedHead) { pr: pr, stands: true }
    else {
      val remembered = pr.settledHeads.foldl({ ...NO_SETTLEMENT, head: c.head }, (acc, s) => if (s.head == c.head) s else acc)
      { pr: withFence(pr, remembered), stands: true }
    }
  pure def rememberSettled(settled: List[Settlement], pr: PR): List[Settlement] = {
    val kept = settled.select(e => e.head != pr.checkedHead)
    val drop = kept.length() - (SETTLED - 1)
    (if (drop > 0 and FAULT != "settled-unbounded") kept.slice(drop, kept.length()) else kept).append(fenceEntry(pr))
  }
  pure def sameSettlement(a: Settlement, b: Settlement): bool =
    a.head == b.head and a.generation == b.generation and a.snapshot == b.snapshot and a.runs == b.runs
      and a.failing == b.failing and a.cancelled == b.cancelled and a.statuses == b.statuses

  // p5c (INFRA-5221 R3): a settlement that stands for no head the record holds is kept with its
  // head, and applied once that head arrives (keepEarly, then advance's applyKept).
  pure def keepEarly(pr: PR, c: Settlement): PR =
    if (FAULT == "early-dropped" or pr.early.foldl(false, (b, e) => b or sameSettlement(e, c))) pr
    else { ...pr, early: pr.early.append(c) }

  // settle: a settlement that stands for the head and is newer than its fence applies and is
  // remembered; a reset fence's remembered result shows again unless the settlement is stale.
  pure def settle(pr: PR, c: Settlement): Settled = {
    val sf = SettlementFor(pr, c)
    if (not(sf.stands)) { pr: keepEarly(pr, c), changed: false }
    else {
      val applied = ApplySettlement(sf.pr, c)
      if (applied.changed) { pr: { ...applied.pr, settledHeads: rememberSettled(applied.pr.settledHeads, applied.pr) }, changed: true }
      else if (sf.pr.checkedHead != pr.checkedHead and ClassifySettlement(sf.pr, c) != "stale") { pr: sf.pr, changed: true }
      else { pr: pr, changed: false }
    }
  }
  pure def applyKept(pr: PR): PR = {
    val due = pr.early.select(e => e.head == pr.head)
    if (due.length() == 0) pr
    else due.foldl({ ...pr, early: pr.early.select(e => e.head != pr.head) }, (acc, c) => settle(acc, c).pr)
  }

  // judgementOf, withJudgement, JudgementChanged.
  pure def judgementOf(pr: PR): Judgement = { head: pr.head, checkedHead: pr.checkedHead, runsSet: pr.runsSet, runs: pr.runs,
    generation: pr.generation, snapshot: pr.snapshot, failing: pr.failing, cancelled: pr.cancelled, statuses: pr.statuses,
    moves: pr.moves, early: pr.early, mergeable: pr.mergeable, mergeState: pr.mergeState, stateReadAt: pr.stateReadAt,
    stateHead: pr.stateHead, requested: pr.requested, headChecks: pr.headChecks, nullReads: pr.nullReads,
    nullSince: pr.nullSince, evidenceAt: pr.evidenceAt }
  pure def withEvidence(pr: PR, j: Judgement): PR = { ...pr, mergeable: j.mergeable, mergeState: j.mergeState,
    stateReadAt: j.stateReadAt, stateHead: j.stateHead, requested: j.requested, headChecks: j.headChecks,
    evidenceAt: j.evidenceAt, nullReads: j.nullReads, nullSince: j.nullSince }
  pure def withJudgement(pr: PR, j: Judgement): PR = {
    val fenced = { ...pr, head: j.head, checkedHead: j.checkedHead, failing: j.failing, cancelled: j.cancelled,
      runsSet: j.runsSet, runs: j.runs, generation: j.generation, snapshot: j.snapshot, statuses: j.statuses,
      moves: j.moves, early: j.early }
    if (pr.mergeState == "") withEvidence(fenced, j) else fenced
  }
  pure def JudgementChanged(before: PR, after: PR): bool =
    before.head != after.head or before.checkedHead != after.checkedHead or before.failing != after.failing
      or before.cancelled != after.cancelled or before.runsSet != after.runsSet or before.runs != after.runs
      or before.generation != after.generation or before.snapshot != after.snapshot or before.statuses != after.statuses

  // advance: the move to a new head by the move arrival names; GitHub's verdict and its read time
  // go with the move; the chain's pushes join the moves made; p5c's kept settlements of the head
  // apply.
  pure def advance(pr: PR, arrival: Arrival, tip: str, names: List[Named]): Advanced = {
    val read = arrivalPushes(pr, arrival, tip, names)
    val chain = if (read.path) read.pushes else chainOf(read.pushes, pr.head, tip)
    val chainOk = read.path or chain.length() > 0
    val cleared = if (tip != pr.head and FAULT != "stamp-kept-over-move")
      { ...pr, mergeable: "", mergeState: "", stateReadAt: 0, stateHead: "", requested: -1, headChecks: "",
        evidenceAt: 0, nullReads: 0, nullSince: 0 } else pr
    val moved = if (not(read.waits)) { ...cleared, moves: madeMoves(cleared.moves, pr.head, tip, chain, chainOk, cleared.pushes) } else cleared
    val left = { ...moved, pushes: unspentPushes(moved.pushes, moved.moves, true), head: tip }
    { pr: applyKept(left), chained: chainOk and not(read.waits), names: read.names }
  }

  // applyStep, runStep, replayRun, withStep.
  pure def applyStep(pr: PR, step: Step, names: List[Named], since: int): Advanced =
    if (step.kind == "head") advance(pr, { before: step.before, sender: step.sender, at: step.at, since: since }, step.head, names)
    else if (step.kind == "settlement") { pr: settle(pr, step.settlement).pr, chained: true, names: names }
    else { pr: { ...pr, checkedHead: "", failing: [], cancelled: [], runsSet: false, runs: [], generation: 0, snapshot: "", statuses: [] },
      chained: true, names: names }
  pure def replayRun(pr: PR): PR = {
    val hr = runOf(pr.hrun)
    val live = pr.pushes
    val anchored = { ...withJudgement(pr, hr.anchor), settledHeads: hr.settled, pushes: hr.pushes, hrun: NoRun }
    val spentMoves = anchored.pushes.foldl(anchored.moves, (ms, p) => pushedMoves(ms, p).moves)
    val start = { ...anchored, moves: spentMoves, pushes: unspentPushes(anchored.pushes, spentMoves, false) }
    val n = hr.steps.length()
    val walked = range(0, n).foldl({ at: start, names: hr.names, since: hr.since, before: List(), unchained: List() }, (st, i) => {
      val step = hr.steps[i]
      val b = { judgement: judgementOf(st.at), pushes: st.at.pushes, names: st.names, since: st.since, settled: st.at.settledHeads }
      val r = applyStep(st.at, step, st.names, st.since)
      { at: r.pr, names: r.names, since: if (step.kind == "head") step.at else st.since, before: st.before.append(b),
        unchained: if (step.kind == "head" and not(r.chained)) st.unchained.append(i) else st.unchained }
    })
    val at0 = walked.at
    val at1 = if (pr.mergeState != "" and at0.head == pr.head) withEvidence(at0, judgementOf(pr)) else at0
    val bound = if (FAULT == "run-unbounded") n + 1 else RUN_STEPS
    val waiting = walked.unchained.foldl(n, (w, i) => if (w == n and i >= n - bound) i else w)
    val reopened = if (waiting < n) {
      val b = walked.before[waiting]
      { ...at1, hrun: Open({ anchor: b.judgement, pushes: b.pushes, names: b.names, since: b.since, settled: b.settled,
        steps: hr.steps.slice(waiting, n) }) }
    } else at1
    { ...reopened, pushes: unspentPushes(live, reopened.moves, false) }
  }
  pure def runStep(pr: PR, step: Step): PR = {
    val hr = runOf(pr.hrun)
    replayRun({ ...pr, hrun: Open({ ...hr, steps: hr.steps.append(step) }) })
  }
  pure def withStep(pr: PR, step: Step): PR = if (isOpen(pr.hrun)) runStep(pr, step) else applyStep(pr, step, [], 0).pr

  // AdvancePullRequestHead: a head that arrives before every push of its move opens a head run,
  // and one that arrives while a run is open joins it.
  pure def headStep(tip: str, a: Arrival): Step = { kind: "head", head: tip, before: a.before, sender: a.sender, at: a.at, settlement: NO_SETTLEMENT }
  pure def AdvancePullRequestHead(pr: PR, arrival: Arrival, tip: str): PR =
    if (not(isOpen(pr.hrun)) and ((chained(arrivalPushes(pr, arrival, tip, []), pr.head, tip)
        and not(arrivalPushes(pr, arrival, tip, []).waits)) or pr.head == ""))
      advance(pr, arrival, tip, []).pr
    else {
      val opened = if (isOpen(pr.hrun)) pr
        else { ...pr, hrun: Open({ anchor: judgementOf(pr), pushes: pr.pushes, names: [], since: pr.headUpdatedAt, settled: pr.settledHeads, steps: [] }) }
      val stepped = runStep(opened, headStep(tip, arrival))
      { ...stepped, pushes: unspentPushes(stepped.pushes, stepped.moves, true) }
    }

  // NameMove and inAGap: a late synchronize names the move an arrival of the open run waits for.
  pure def inAGap(hr: HeadRun, named: Named): bool =
    hr.steps.foldl({ found: false, since: hr.since, prev: hr.anchor.head }, (st, s) =>
      if (st.found or s.kind != "head") st
      else if (s.before != "" and s.sender != "" and not(LateLifecycle(s.at, named.at)) and inWindow(named, st.prev, st.since))
        { ...st, found: true }
      else { found: false, since: s.at, prev: s.head }).found
  pure def NameMove(pr: PR, named: Named): PR =
    if (not(isOpen(pr.hrun)) or named.before == "" or named.sha == "" or named.sender == "" or named.before == named.sha
        or not(inAGap(runOf(pr.hrun), named)) or namedAlready(runOf(pr.hrun).names, named)) pr
    else {
      val hr = runOf(pr.hrun)
      val names = hr.names.append(named)
      replayRun({ ...pr, hrun: Open({ ...hr, names: if (names.length() > MOVES and FAULT != "names-unbounded") names.slice(names.length() - MOVES, names.length()) else names }) })
    }

  // Reopen: moved to head as a synchronize would move it, its fence emptied. A reopen that names no
  // head moves none (MovesBy, #6418); the fault restores 5dd96109's test, head != pr.head.
  pure def Reopen(pr: PR, tip: str): PR = {
    val moves = if (FAULT == "reopen-empty-moves") tip != pr.head else MovesBy(pr, tip)
    val moved = if (moves) AdvancePullRequestHead(pr, { before: "", sender: "", at: 0, since: 0 }, tip) else pr
    withStep(moved, { kind: "reopen", head: "", before: "", sender: "", at: 0, settlement: NO_SETTLEMENT })
  }

  // ApplyCheckSettlement and redundantSettlement: inside a head run a settlement is a step, unless
  // a copy of it is a step already and it changes nothing now (#6418). The fault restores
  // 5dd96109's rule: a copy with no head or reopen after it is dropped, whatever it changes.
  pure def redundantSettlement(pr: PR, c: Settlement): bool =
    if (FAULT == "redundant-copy")
      range(0, runOf(pr.hrun).steps.length()).foldl({ decided: false, drop: false }, (st, k) => {
        val held = runOf(pr.hrun).steps[runOf(pr.hrun).steps.length() - 1 - k]
        if (st.decided) st
        else if (held.kind == "head" or held.kind == "reopen") { decided: true, drop: false }
        else if (held.kind == "settlement" and sameSettlement(held.settlement, c)) { decided: true, drop: true }
        else st
      }).drop
    else runOf(pr.hrun).steps.foldl({ decided: false, drop: false }, (st, held) =>
      if (st.decided or held.kind != "settlement" or not(sameSettlement(held.settlement, c))) st
      else {
        val applied = settle(pr, c)
        { decided: true, drop: not(applied.changed) and applied.pr.early == pr.early }
      }).drop
  pure def ApplyCheckSettlement(pr: PR, c: Settlement): Settled =
    if (not(isOpen(pr.hrun))) settle(pr, c)
    else if (redundantSettlement(pr, c)) { pr: pr, changed: false }
    else {
      val replayed = runStep(pr, { kind: "settlement", head: "", before: "", sender: "", at: 0, settlement: c })
      { pr: replayed, changed: JudgementChanged(pr, replayed) }
    }

  // ApplyPushDropping with cappedCopies, boundedPushes, withoutKeys and newestOfKeys.
  pure def withoutKeys(pushes: List[Push], gone: Set[(str, str)]): List[Push] = pushes.select(p => not(gone.contains((p.before, p.sha))))
  pure def cappedCopies(pushes: List[Push], push: Push): { pushes: List[Push], gone: PushOpt } = {
    val at = range(0, pushes.length()).foldl([], (acc, i) => if (sameKey(pushes[i], push)) acc.append(i) else acc)
    if (at.length() <= WAITING + 1 or FAULT == "copies-unbounded") { pushes: pushes, gone: NoPush }
    else { pushes: removeAt(pushes, at[1]), gone: SomePush(pushes[at[1]]) }
  }
  pure def boundedPushes(pushes: List[Push], tip: str): { pushes: List[Push], gone: Set[(str, str)] } = {
    val onPath = onPathFrom(pushes, tip)
    val waitKeys = range(0, pushes.length()).foldl([], (acc, i) => {
      val k = (pushes[i].before, pushes[i].sha)
      val last = range(i + 1, pushes.length()).foldl(true, (b, j) => b and not(sameKey(pushes[j], pushes[i])))
      if (not(onPath.contains(k)) and last) acc.append(k) else acc
    })
    if (waitKeys.length() <= WAITING or FAULT == "waiting-unbounded") { pushes: pushes, gone: Set() }
    else {
      val gone = waitKeys.slice(0, waitKeys.length() - WAITING).foldl(Set(), (s, k) => s.union(Set(k)))
      { pushes: withoutKeys(pushes, gone), gone: gone }
    }
  }
  pure def ApplyPushDropping(pr: PR, push: Push): { pr: PR, waiting: List[Push], repeat: PushOpt, copy: PushOpt } = {
    val pm = pushedMoves(pr.moves, push)
    val capped = cappedCopies(unspentPushes(pr.pushes.append(push), pm.moves, false), push)
    val bounded = boundedPushes(capped.pushes, pr.head)
    val waiting = newestOfEachMove(capped.pushes).select(p => bounded.gone.contains((p.before, p.sha)))
    val recorded = { ...pr, moves: pm.moves, pushes: bounded.pushes }
    if (not(isOpen(pr.hrun))) { pr: recorded, waiting: waiting, repeat: pm.gone, copy: capped.gone }
    else {
      val hr = runOf(pr.hrun)
      val runPushes = cappedCopies(withoutKeys(hr.pushes.append(push), bounded.gone), push).pushes
      val spent = match pm.gone { | NoPush => runPushes | SomePush(g) => withoutCopies(runPushes, [g]) }
      { pr: replayRun({ ...recorded, hrun: Open({ ...hr, pushes: spent }) }), waiting: waiting, repeat: pm.gone, copy: capped.gone }
    }
  }
  pure def ApplyPush(pr: PR, push: Push): PR = ApplyPushDropping(pr, push).pr

  // CodeOnItsWay, ApprovalStands, ApprovalSetAside, HeadRuns, ChecksConcludedOnHead.
  pure def CodeOnItsWay(pr: PR): bool = pathFrom(pr.pushes.select(p => p.sha != NO_COMMIT), pr.head, true).size() > 0
  pure def ApprovalStands(pr: PR, reviewed: str): bool = reviewed != "" and reviewed == pr.head and not(CodeOnItsWay(pr))
  pure def ApprovalSetAside(pr: PR, reviewed: str): bool = reviewed != "" and not(ApprovalStands(pr, reviewed)) and not(CodeOnItsWay(pr))
  pure def ChecksConcludedOnHead(pr: PR): bool = pr.runs.foldl(false, (b, r) => b or (r.head != "" and r.head == pr.head))
}
