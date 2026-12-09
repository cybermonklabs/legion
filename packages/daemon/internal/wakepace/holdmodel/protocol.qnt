// Limiter.Reserve, Pacer and Place, with INFRA-6266 R5's report-driven capacity hold.
// One tick is 30 seconds; a positive rate is one wake/minute (interval 2), window 2,
// lease 4. Time is wall time, as Round(0) makes the production times.
module hold_protocol {
  pure val FAULT = ""
  pure val WINDOW = 2
  pure val LEASE = 4
  pure val IDS = Set(0, 1)
  type Place = { state: str, queue: int, joined: int, at: int, turns: int, bind: int, heldForCapacity: bool }
  type Refusal = { claim: int, generation: int, number: int, at: int }
  type HostRefusal = { number: int, at: int }
  type Count = { generation: int, count: int, refusals: List[HostRefusal] }
  type Entry = { number: int, ageMs: int }
  type Packet = { generation: int, count: int, entries: List[Entry] }
  type Seen = { generation: int, count: int }
  type Reservation = { now: int, at: int }
  type NewWork = { at: int, kind: str, count: int }
  type Release = { id: int, bind: int, at: int, queue: int, turns: int }
  type Line = { kind: str, until: int, cause: List[Refusal] }
  pure def claimsOf(rs: List[Refusal]): Set[int] = rs.foldl(Set(), (xs, r) => xs.union(Set(r.claim)))
  type State = {
    now: int, interval: int, burst: int, tat: int,
    queues: List[List[int]], firstRun: int, turns: int, pending: int, held: bool,
    places: List[Place], callbacks: List[Release], owedReleases: Set[int],
    until: int, endTimers: List[int], staleTurns: List[int], ended: bool, began: int, cause: List[Refusal], reports: List[Refusal],
    plugins: List[Count], payloads: List[List[Packet]], seen: List[Seen],
    waiting: int, free: int, heldAdmissions: int, paused: bool, entryOwed: bool, continuationOwed: bool, restoreOwed: bool,
    // Outputs of this event, not adapter-owned state: reservations, let-outs, callbacks,
    // report sink calls, admission decisions, log lines and synchronous query results.
    reservations: List[Reservation], outs: List[Release], called: List[Release], delivered: List[Refusal],
    promoted: int, passes: int, newWork: List[NewWork], lines: List[Line], runs: List[str], gateResult: str, allocated: int,
    entryStarts: int, entryContinues: int, slotRestores: int, entryQuery: bool, firedEnd: int,
    queryLet: bool, queryMark: bool, queryAt: int, queryTurns: int, queryQueue: int
  }
  pure val EMPTY: Place = { state: "free", queue: 0, joined: 0, at: 0, turns: 0, bind: 0, heldForCapacity: false }
  pure val COUNT: Count = { generation: 1, count: 0, refusals: List() }
  pure val PACKET: Packet = { generation: 1, count: 0, entries: List() }
  pure val SEEN: Seen = { generation: 1, count: 0 }
  pure def clampBurst(raw: int): int = if (raw < 1) (if (FAULT == "bad-burst") 2 else 1) else raw
  pure def fresh(rate: int, burst: int): State = {
    now: 1, interval: if (rate <= 0) 0 else 2, burst: clampBurst(burst), tat: 0,
    queues: List(List(), List()), firstRun: 0, turns: 0, pending: 0, held: false,
    places: List(EMPTY, EMPTY), callbacks: List(), owedReleases: Set(),
    until: 0, endTimers: List(), staleTurns: List(), ended: false, began: 0, cause: List(), reports: List(),
    plugins: List(COUNT, COUNT), payloads: List(List(PACKET), List(PACKET)), seen: List(SEEN, SEEN),
    waiting: 0, free: 2, heldAdmissions: 0, paused: false, entryOwed: false, continuationOwed: false, restoreOwed: false,
    reservations: List(), outs: List(), called: List(), delivered: List(),
    promoted: 0, passes: 0, newWork: List(), lines: List(), runs: List(), gateResult: "", allocated: 0,
    entryStarts: 0, entryContinues: 0, slotRestores: 0, entryQuery: false, firedEnd: 0,
    queryLet: false, queryMark: false, queryAt: 0, queryTurns: 0, queryQueue: 0
  }
  pure def clear(a: State): State = { ...a,
    reservations: List(), outs: List(), called: List(), delivered: List(), promoted: 0, passes: 0, newWork: List(),
    lines: List(), runs: List(), gateResult: "", allocated: 0,
    entryStarts: 0, entryContinues: 0, slotRestores: 0, entryQuery: false, firedEnd: 0,
    queryLet: false, queryMark: false, queryAt: 0, queryTurns: 0, queryQueue: 0 }
  pure def maxInt(a: int, b: int): int = if (a > b) a else b
  pure def minInt(a: int, b: int): int = if (a < b) a else b
  pure def inHold(a: State): bool = a.until > a.now and not(a.ended)
  pure def waiting(a: State): int = a.queues.nth(0).length() + a.queues.nth(1).length()
  type View = { until: int, cause: List[Refusal], wakes: int, admissions: int }
  pure def view(a: State): View =
    if (not(inHold(a)) or FAULT == "state-hides-hold") { until: 0, cause: List(), wakes: 0, admissions: 0 }
    else { until: a.until, cause: a.cause, wakes: waiting(a), admissions: a.heldAdmissions }
  pure def putPlace(a: State, id: int, p: Place): State = { ...a, places: a.places.replaceAt(id, p) }
  pure def without(xs: List[int], id: int): List[int] = xs.select(x => x != id)
  // Queue 1 is First, queue 0 Second. run saturates at 3: share distinguishes no larger value.
  pure def share(first: int, second: int, firstRun: int): int =
    if (first > 0 and (second == 0 or firstRun < 3 or FAULT == "strict-priority")) 1
    else if (second > 0) 0 else -1
  pure def order(a: State): List[int] = {
    val finish = List(0, 1).foldl({ qs: a.queues, firstRun: a.firstRun, ids: List() }, (x, _) => {
      val q = share(x.qs.nth(1).length(), x.qs.nth(0).length(), x.firstRun)
      if (q == -1) x else {
        val line = x.qs.nth(q)
        { qs: x.qs.replaceAt(q, line.slice(1, line.length())),
          firstRun: if (q == 1) minInt(x.firstRun + 1, 3) else 0, ids: x.ids.append(line.nth(0)) }
      }
    })
    finish.ids
  }
  // ahead plays the same share forward over both queues, as Pacer.ahead does.
  pure def ahead(a: State, id: int): int = {
    val ids = order(a)
    if (ids.length() > 0 and ids.nth(0) == id) 0
    else if (ids.length() > 1 and ids.nth(1) == id) 1 else -1
  }
  pure def estimate(a: State, id: int): int = {
    val p = a.places.nth(id)
    val n = ahead(a, id)
    if (p.state == "out") p.at else if (n < 0) 0
    else if (a.until > 0 and not(a.ended) and FAULT != "estimate-ignores-hold") {
      val first = maxInt(a.now, a.until)
      if (n == 0) first else maxInt(a.now,
        maxInt(a.until + (a.burst - 1) * a.interval, first) + a.interval - (a.burst - 1) * a.interval)
    } else a.pending + n * a.interval
  }
  pure def before(a: State, id: int, other: int, samePacer: bool): bool =
    samePacer and ahead(a, id) >= 0 and ahead(a, other) >= 0 and ahead(a, id) < ahead(a, other)
  // GCRA, branch for branch: idle burst has no jitter; a paced reservation's jitter
  // pushes its arrival as well as its release. The defensive clamp also handles bad jitter.
  pure def reserve(a: State, jitter: int): (State, int) = {
    if (a.interval == 0) ({ ...a, reservations: a.reservations.append({ now: a.now, at: a.now }) }, a.now)
    else {
      val base = a.tat - (a.burst - 1) * a.interval
      val paced = base > a.now
      val release = if (paced) maxInt(a.now, base + jitter) else a.now
      val arrival = if (paced)
        (if (FAULT == "jitter-not-charged") base else release) + (a.burst - 1) * a.interval else a.now
      ({ ...a, tat: maxInt(a.tat, arrival) + (if (FAULT == "uncharged-reserve") 0 else a.interval),
        reservations: a.reservations.append({ now: a.now, at: release }) }, release)
    }
  }
  pure def letOut(a: State, id: int, turns: int): State = {
    val p = a.places.nth(id)
    val out = { id: id, bind: p.bind, at: a.now, queue: p.queue, turns: turns }
    { ...putPlace(a, id, { ...p, state: "out", at: a.now, turns: turns }),
      outs: a.outs.append(out), firstRun: if (p.queue == 1) minInt(a.firstRun + 1, 3) else 0 }
  }
  pure def enqueue(a: State, id: int): State = {
    val p = a.places.nth(id)
    { ...putPlace(a, id, { ...p, joined: a.turns }),
      queues: a.queues.replaceAt(p.queue, a.queues.nth(p.queue).append(id)) }
  }
  pure def join(a: State, id: int, q: int, jitter: int): State = {
    val created = { ...putPlace(a, id, { ...EMPTY, state: "wait", queue: q, heldForCapacity: inHold(a) }), allocated: a.allocated + 1 }
    if (inHold(a) or a.held or waiting(a) > 0) {
      val queued = enqueue(created, id)
      if (FAULT == "join-draws-a-token" and not(inHold(a))) reserve(queued, jitter)._1 else queued
    } else {
      val result = reserve(created, jitter)
      val b = result._1
      val at = result._2
      if (at <= a.now) letOut(b, id, 0)
      else enqueue({ ...b, pending: at, held: true }, id)
    }
  }
  // The end empties the burst accumulated during the hold, leaving one token at until.
  // A delayed timer still accounts from until, not from when its goroutine finally runs.
  pure def applyEnd(a: State): State =
    if (a.until == 0 or a.ended or a.now < a.until) a
    else {
      val b = { ...a, ended: true,
        tat: if (FAULT == "refill-at-end") a.tat else a.until + (a.burst - 1) * a.interval,
        lines: a.lines.append({ kind: "end", until: a.until, cause: List() }) }
      if (FAULT == "end-no-pass") b else entryDecision(admission(b), "converge-new")
    }
  pure def turn(a: State, jitter: int): State = {
    // A pre-hold pending token cannot escape the hold merely because its timer ran late.
    val blocked = a.until > 0 and not(a.ended) and a.pending < a.until and FAULT != "release-in-hold"
    val ended = applyEnd(a)
    val b = { ...ended, held: false, turns: a.turns + 1 }
    if (blocked or (inHold(b) and FAULT != "release-in-hold")) b
    else {
      val q = share(b.queues.nth(1).length(), b.queues.nth(0).length(), b.firstRun)
      val c = if (q == -1) b else {
        val line = b.queues.nth(q)
        val id = line.nth(0)
        val p = b.places.nth(id)
        val out = letOut({ ...b, queues: b.queues.replaceAt(q, line.slice(1, line.length())) }, id, b.turns - p.joined)
        val release = { id: id, bind: p.bind, at: b.now, queue: p.queue, turns: b.turns - p.joined }
        { ...putPlace(out, id, { ...out.places.nth(id), bind: 0 }),
          owedReleases: if (p.bind == 0) out.owedReleases else out.owedReleases.union(Set(id)),
          callbacks: if (p.bind == 0) out.callbacks else out.callbacks.append(release) }
      }
      if (waiting(c) == 0 or inHold(c)) c else {
        val result = reserve(c, jitter)
        { ...result._1, held: true, pending: result._2 }
      }
    }
  }
  pure def firstTime(xs: List[int]): int = xs.foldl(0, (best, at) => if (best == 0 or at < best) at else best)
  pure def removeTime(xs: List[int], at: int): List[int] = {
    val result = xs.foldl({ removed: false, kept: List() }, (x, t) =>
      if (not(x.removed) and t == at) { ...x, removed: true } else { ...x, kept: x.kept.append(t) })
    result.kept
  }
  // A caller arriving after the lease expires settles it before taking another token.
  // The old timer remains observable, but its discarded reservation cannot release twice.
  pure def settleEnd(a: State, jitter: int): State = {
    val ending = a.until > 0 and not(a.ended) and a.now >= a.until
    val ended = applyEnd(a)
    val b = if (ending and ended.held and ended.pending < a.until)
      { ...ended, held: false, staleTurns: ended.staleTurns.append(ended.pending) } else ended
    if (inHold(b) or b.held or waiting(b) == 0) b else {
      val r = reserve(b, jitter)
      val armed = { ...r._1, held: true, pending: r._2 }
      if (r._2 <= b.now) turn(armed, jitter) else armed
    }
  }
  pure def endHold(a: State, at: int, jitter: int): State = {
    val b = { ...a, endTimers: removeTime(a.endTimers, at), firedEnd: at }
    if (at < a.until and FAULT == "stale-end-ends-lease") settleEnd({ ...b, until: at }, jitter)
    else if (at != a.until or a.now < a.until) b else settleEnd(b, jitter)
  }
  pure def due(a: State, until: int): bool =
    (a.held and a.pending <= until) or
    (firstTime(a.endTimers) > 0 and firstTime(a.endTimers) <= until) or
    (firstTime(a.staleTurns) > 0 and firstTime(a.staleTurns) <= until)
  pure def fire(a: State, until: int, late: bool, jitter: int): State = {
    val times = (if (a.held) List(a.pending) else List()).concat(a.endTimers).concat(a.staleTurns)
    val at = firstTime(times)
    if (not(due(a, until))) a else {
      val b = { ...a, now: if (late) until else maxInt(a.now, at) }
      if (a.held and at == a.pending) turn(b, jitter)
      else if (firstTime(a.endTimers) == at) endHold(b, at, jitter)
      else { ...b, staleTurns: removeTime(b.staleTurns, at) }
    }
  }
  pure def move(a: State, delta: int, late: bool, jitter: int): State = {
    val until = a.now + delta
    val n = if (FAULT == "move-admits-in-hold" and inHold(a)) minInt(a.waiting, a.free) else 0
    val base = if (n == 0) a else { ...a, waiting: a.waiting - n, free: a.free - n, promoted: a.promoted + n,
      newWork: a.newWork.append({ at: a.now, kind: "issue", count: n }) }
    // Each already-armed end/stale callback can fire once; four extra turns suffice for two places.
    val b = base.endTimers.concat(base.staleTurns).concat(List(0, 0, 0, 0)).foldl(base, (x, _) => fire(x, until, late, jitter))
    { ...b, now: until, reports: b.reports.select(r => r.at >= until - 2 * WINDOW) }
  }
  pure def bind(a: State, id: int, release: int): State = {
    val p = a.places.nth(id)
    if (p.state == "out") { ...a, owedReleases: a.owedReleases.exclude(Set(id)), queryLet: true, queryAt: p.at, queryTurns: p.turns, queryQueue: p.queue }
    else if (p.state == "wait") putPlace(a, id, { ...p, bind: release }) else a
  }
  pure def leave(a: State, id: int): State = {
    val p = a.places.nth(id)
    if (p.state != "wait") a
    else if (FAULT == "leave-keeps-place") a
    else { ...putPlace(a, id, { ...p, state: "gone", bind: 0 }), owedReleases: a.owedReleases.exclude(Set(id)),
      queues: a.queues.replaceAt(p.queue, without(a.queues.nth(p.queue), id)) }
  }
  pure def mark(a: State, id: int): State = {
    val p = a.places.nth(id)
    if (p.queue != 0 or p.state != "wait") a else {
      val first = a.queues.nth(1)
      { ...putPlace(a, id, { ...p, queue: 1 }), queryMark: true,
        queues: List(without(a.queues.nth(0), id),
          if (FAULT == "mark-to-front") List(id).concat(first) else first.append(id)) }
    }
  }
  pure def callback(a: State, index: int): State = {
    val r = a.callbacks.nth(index)
    { ...a, owedReleases: a.owedReleases.exclude(Set(r.id)), callbacks: a.callbacks.slice(0, index).concat(a.callbacks.slice(index + 1, a.callbacks.length())),
      called: if (FAULT == "callback-twice") List(r, r) else List(r) }
  }
  // Approved plan v50: no timestamp is inferred from an omitted cumulative increment.
  // A newly delivered refusal can complete a span whose newest refusal arrived earlier.
  pure def addRefusal(a: State, r: Refusal): State = {
    val pool = a.reports.append(r).select(x => x.at >= a.now - (if (FAULT == "drop-older-span") 1 else 2) * WINDOW)
    val best = pool.foldl({ until: 0, cause: List() }, (x, newest) => {
      val span = pool.select(y => y.at >= newest.at - WINDOW and y.at <= newest.at)
      val containsNew = r.at >= newest.at - WINDOW and r.at <= newest.at
      val arrivalOrder = FAULT != "arrival-order-window" or newest.at == r.at
      val trips = span.length() >= (if (FAULT == "two-reports-trip") 2 else 3)
        and (claimsOf(span).size() >= 2 or FAULT == "one-claim-trips")
      val preferred = x.until == 0 or (if (FAULT == "earliest-span-wins") newest.at + LEASE < x.until else newest.at + LEASE >= x.until)
      if (containsNew and arrivalOrder and trips and preferred)
        { until: newest.at + LEASE, cause: span } else x
    })
    val trip = best.until > a.now and (a.interval > 0 or FAULT == "hold-at-rate-zero")
    val b = { ...a, reports: pool, delivered: a.delivered.append(r) }
    if (not(trip) or best.until < a.until) b else {
      val until = if (FAULT == "receipt-time-lease") a.now + LEASE
        else if (inHold(a) and FAULT == "do-not-extend") a.until else best.until
      { ...b, until: until, endTimers: if (until == a.until and not(a.ended)) a.endTimers else a.endTimers.append(until), ended: false,
        places: b.places.foldl(List(), (xs, p) => xs.append(
          if (FAULT == "recall-released-place" and p.state == "out") { ...p, state: "gone" }
          else if (p.state == "wait") { ...p, heldForCapacity: true } else p)),
        began: if (inHold(a)) a.began else a.now, cause: best.cause,
        lines: if (not(inHold(a)) or FAULT == "log-every-trip")
          b.lines.append({ kind: "start", until: until, cause: best.cause }) else b.lines }
    }
  }
  pure def snapshot(a: State, claim: int): Packet = {
    val p = a.plugins.nth(claim)
    val recent = p.refusals.select(r => r.at >= a.now - WINDOW)
    val kept = if (FAULT == "unbounded-report-list") recent else recent.slice(0, minInt(8, recent.length()))
    { generation: p.generation, count: p.count,
      entries: kept.foldl(List(), (xs, r) => xs.append({ number: r.number, ageMs: (a.now - r.at) * 30000 })) }
  }
  pure def report(a: State, claim: int, p: Packet): State = {
    val old = a.seen.nth(claim)
    val stale = p.generation != a.plugins.nth(claim).generation or p.generation < old.generation
    val previous = if (p.generation == old.generation) old.count else 0
    // Compare the whole newest-first batch to the same pre-batch mark.
    val entries = if (stale) List() else p.entries.select(r =>
      (r.number > previous or FAULT == "redeliver-count") and r.ageMs >= 0 and r.ageMs <= 60000)
    val highest = entries.foldl(previous, (n, r) => maxInt(n, r.number))
    val seen = if (stale or FAULT == "seen-not-advanced") old
      else { generation: p.generation, count: highest }
    val recorded = if (FAULT == "older-lowers-seen" and (stale or p.count < old.count))
      { generation: p.generation, count: p.count } else seen
    val b = { ...a, seen: a.seen.replaceAt(claim, recorded) }
    returnBatch(b, claim, p.generation, if (FAULT == "sequential-batch-mark") entries.slice(0, minInt(1, entries.length())) else entries)
  }
  pure def returnBatch(a: State, claim: int, generation: int, entries: List[Entry]): State =
    entries.foldl(a, (x, r) => addRefusal(x, {
      claim: claim, generation: generation, number: r.number, at: a.now - r.ageMs / 30000 }))
  pure def refusal(a: State, claim: int, send: bool): State = {
    val p = a.plugins.nth(claim)
    val host = { ...p, count: p.count + 1, refusals: List({ number: p.count + 1, at: a.now }).concat(p.refusals) }
    val updated = { ...a, plugins: a.plugins.replaceAt(claim, host) }
    val packet = snapshot(updated, claim)
    val b = { ...updated, payloads: updated.payloads.replaceAt(claim, updated.payloads.nth(claim).append(packet)) }
    if (send) report(b, claim, packet) else b
  }
  pure def admission(a: State): State = {
    val held = inHold(a) and FAULT != "admit-in-hold"
    val n = if (a.paused or held) 0 else minInt(a.waiting, a.free)
    { ...a, waiting: a.waiting - n, free: a.free - n, promoted: a.promoted + n, passes: a.passes + 1,
      newWork: if (n == 0) a.newWork else a.newWork.append({ at: a.now, kind: "issue", count: n }),
      heldAdmissions: if (held and not(a.paused))
        (if (FAULT == "count-free-not-waiting") a.free else minInt(a.waiting, a.free)) else 0 }
  }
  // reserveWake: pause first, then exempt/controller/off return, then place allocation.
  // runs records invocation of the caller's run callback, not a physical process.
  pure def gate(a: State, kind: str, jitter: int): State =
    if (a.paused and kind != "controller") { ...a, gateResult: "pause" }
    else if (inHold(a) and FAULT == "hold-exempt") { ...a, gateResult: "capacity" }
    else if (kind == "controller" or kind == "person" or a.interval == 0)
      { ...a, gateResult: "ran", runs: a.runs.append(kind) }
    else {
      val id = nextId(a)
      val b = join(a, id, 0, jitter)
      if (b.places.nth(id).state == "out") { ...b, gateResult: "ran", runs: b.runs.append(kind) }
      else { ...bind(b, id, 1), gateResult: "waiting" }
    }
  // New admission and first-entry permission are distinct from continuing existing work.
  pure def entryDecision(a: State, kind: str): State =
    if (kind == "query-entry") { ...a, entryQuery: not(a.paused) and
      (a.continuationOwed or (a.entryOwed and not(inHold(a)))) }
    else if (kind == "converge-new") {
      val allowed = a.entryOwed and not(a.paused) and (not(inHold(a)) or FAULT == "converge-in-hold")
      { ...a, entryOwed: a.entryOwed and not(allowed), entryStarts: if (allowed) 1 else 0,
        newWork: if (allowed) a.newWork.append({ at: a.now, kind: "first", count: 1 }) else a.newWork }
    } else if (kind == "converge-existing") {
      val allowed = a.continuationOwed and not(a.paused) and not(inHold(a) and FAULT == "hold-continuing-entry")
      { ...a, continuationOwed: a.continuationOwed and not(allowed), entryContinues: if (allowed) 1 else 0 }
    } else {
      val allowed = a.restoreOwed and not(a.paused)
      { ...a, restoreOwed: a.restoreOwed and not(allowed), slotRestores: if (allowed) 1 else 0 }
    }
  // The claim/store owns work once a callback or synchronous Bind hands it over.
  // Until that handoff, an outstanding release remains owed across a restart.
  pure def restart(a: State, jitter: int): State = {
    val owed = if (FAULT == "restart-loses-release") Set() else a.owedReleases
    val queued = a.queues.nth(1).concat(a.queues.nth(0))
    val order = List(1, 0).foldl(List(), (xs, q) => xs.concat(
      List(0, 1).select(id => owed.contains(id) and a.places.nth(id).state == "out" and a.places.nth(id).queue == q)
        .concat(queued.select(id => a.places.nth(id).queue == q))))
    val b = { ...a, tat: 0, held: false, pending: 0, firstRun: 0, turns: 0,
      queues: List(List(), List()), callbacks: List(), owedReleases: owed, staleTurns: List(),
      until: if (FAULT == "restart-keeps-hold") a.until else 0,
      endTimers: if (FAULT == "restart-keeps-hold") a.endTimers else List(),
      ended: false, began: 0, cause: List(), reports: List(), seen: List(SEEN, SEEN), heldAdmissions: 0 }
    order.foldl(b, (x, id) => join(x, id, a.places.nth(id).queue, jitter))
  }
  pure val EVENTS = Set("first", "second", "controller", "person", "worker", "pause", "resume",
    "tick", "late", "elapse", "service", "restart", "issue", "free", "pass",
    "owe-entry", "owe-continuation", "owe-restore", "query-entry", "converge-new", "converge-existing", "settle-existing",
    "bind0", "bind1", "rebind0", "rebind1", "detach0", "detach1", "leave0", "leave1", "mark0", "mark1",
    "callback0", "callback1", "refuse0", "refuse1", "silent0", "silent1", "report0", "report1", "launch0", "launch1",
    "past0", "past1")
  pure def isPlace(e: str): bool = Set("bind0", "bind1", "rebind0", "rebind1", "detach0", "detach1", "leave0", "leave1", "mark0", "mark1").contains(e)
  pure def isReport(e: str): bool = Set("refuse0", "refuse1", "report0", "report1", "past0", "past1").contains(e)
  pure def idOf(e: str): int = if (Set("bind1", "rebind1", "detach1", "leave1", "mark1", "refuse1", "silent1", "report1", "launch1", "past1", "callback1").contains(e)) 1 else 0
  pure def available(a: State): Set[int] = IDS.filter(id => a.places.nth(id).state != "wait"
    and not(a.owedReleases.contains(id)) and a.callbacks.select(r => r.id == id).length() == 0)
  pure def nextId(a: State): int = if (available(a).contains(0)) 0 else 1
  pure def defaultPacket(a: State, e: str): Packet = {
    val history = a.payloads.nth(idOf(e))
    if (e == "past0" or e == "past1") history.nth(maxInt(0, history.length() - 2)) else snapshot(a, idOf(e))
  }
  pure def canTake(a: State, e: str): bool =
    if (e == "first" or e == "second" or (e == "worker" and not(a.paused) and a.interval > 0)) available(a) != Set()
    else if (isPlace(e)) a.places.nth(idOf(e)).state != "free"
    else if (e == "callback0" or e == "callback1") a.callbacks.length() > idOf(e)
    else if (e == "refuse0" or e == "refuse1" or e == "silent0" or e == "silent1") a.plugins.nth(idOf(e)).count < 9
    else if (e == "launch0" or e == "launch1") a.plugins.nth(idOf(e)).generation < 2
    else if (e == "past0" or e == "past1") a.payloads.nth(idOf(e)).length() > 1
    else if (e == "issue") a.waiting < 2
    else if (e == "free") a.free < 2 else true
  pure def effectBody(a: State, e: str, jitter: int, packet: Packet): State = {
    val b = clear(a)
    val id = idOf(e)
    if (e == "first" or e == "second") join(b, nextId(b), if (e == "first") 1 else 0, jitter)
    else if (e == "controller" or e == "person" or e == "worker") gate(b, e, jitter)
    else if (e == "pause" or e == "resume") { ...b, paused: e == "pause" }
    else if (e == "tick" or e == "late" or e == "service") move(b, if (e == "tick") 1 else if (e == "late") 4 else 0, e != "tick", jitter)
    else if (e == "elapse") { ...b, now: b.now + 4, reports: b.reports.select(r => r.at >= b.now + 4 - 2 * WINDOW) }
    else if (e == "restart") restart(b, jitter)
    else if (e == "issue") admission({ ...b, waiting: b.waiting + 1 })
    else if (e == "free") admission({ ...b, free: b.free + 1 })
    else if (e == "pass") admission(b)
    else if (e == "owe-entry") { ...b, entryOwed: true }
    else if (e == "owe-continuation") { ...b, continuationOwed: true }
    else if (e == "owe-restore") { ...b, restoreOwed: true }
    else if (Set("query-entry", "converge-new", "converge-existing", "settle-existing").contains(e)) entryDecision(b, e)
    else if (e == "bind0" or e == "bind1") bind(b, id, 1)
    else if (e == "rebind0" or e == "rebind1") bind(b, id, 2)
    else if (e == "detach0" or e == "detach1") bind(b, id, 0)
    else if (e == "leave0" or e == "leave1") leave(b, id)
    else if (e == "mark0" or e == "mark1") mark(b, id)
    else if (e == "callback0" or e == "callback1") callback(b, id)
    else if (e == "refuse0" or e == "refuse1") refusal(b, id, true)
    else if (e == "silent0" or e == "silent1") refusal(b, id, false)
    else if (isReport(e)) report(b, id, packet)
    else if (e == "launch0" or e == "launch1") {
      val host = { ...COUNT, generation: 2 }
      { ...b, plugins: b.plugins.replaceAt(id, host),
        payloads: b.payloads.replaceAt(id, b.payloads.nth(id).append({ ...PACKET, generation: 2 })) }
    } else b
  }
  pure def needsEnd(a: State, e: str): bool = a.until > 0 and not(a.ended) and a.now >= a.until
    and (isReport(e) or Set("first", "second", "worker", "pass", "issue", "free", "query-entry", "converge-new", "converge-existing", "settle-existing").contains(e))
  pure def prepare(a: State, e: str, jitter: int): State =
    if (needsEnd(a, e) and FAULT != "lazy-end-ignored") settleEnd(clear(a), jitter) else clear(a)
  pure def combined(a: State, b: State): State = { ...b,
    reservations: a.reservations.concat(b.reservations), outs: a.outs.concat(b.outs), called: a.called.concat(b.called),
    delivered: a.delivered.concat(b.delivered), promoted: a.promoted + b.promoted, passes: a.passes + b.passes,
    newWork: a.newWork.concat(b.newWork), lines: a.lines.concat(b.lines), runs: a.runs.concat(b.runs), allocated: a.allocated + b.allocated }
  pure def effect(a: State, e: str, jitter: int): State = {
    val ready = prepare(a, e, jitter)
    combined(ready, effectBody(ready, e, jitter, defaultPacket(a, e)))
  }

  // Monitors are independent of the faulty decisions. They use the before-state, input
  // and actual outputs, never FAULT. Ghost history distinguishes the witnessed cases.
  type Ghost = {
    previousRelease: int, previousPaced: bool, history: List[int],
    endAt: int, sinceEnd: int, heldReleased: int, rawBurst: int, zeroReports: int,
    restartedHold: bool, exemptRuns: Set[str], leftPending: bool, heldTurn: bool
  }
  pure val GHOST: Ghost = {
    previousRelease: 0, previousPaced: false, history: List(), endAt: 0, sinceEnd: 0,
    heldReleased: 0, rawBurst: 1, zeroReports: 0, restartedHold: false,
    exemptRuns: Set(), leftPending: false, heldTurn: false
  }
  pure def incoming(a: State, e: str, chosen: Packet): Packet =
    if (e == "refuse0" or e == "refuse1") snapshot(refusal(clear(a), idOf(e), false), idOf(e)) else chosen
  pure def expectedNew(a: State, e: str, p: Packet): List[Refusal] = {
    val id = idOf(e)
    val old = a.seen.nth(id)
    val before = if (old.generation == p.generation) old.count else 0
    if (not(isReport(e)) or p.generation != a.plugins.nth(id).generation or p.generation < old.generation) List()
    else p.entries.foldl(List(), (xs, entry) =>
      if (entry.number <= before or entry.ageMs < 0 or entry.ageMs > 60000) xs else xs.append({
        claim: id, generation: p.generation, number: entry.number, at: a.now - entry.ageMs / 30000 }))
  }
  pure def expectedSeen(a: State, e: str, p: Packet, rs: List[Refusal]): Seen = {
    val old = a.seen.nth(idOf(e))
    if (not(isReport(e)) or p.generation != a.plugins.nth(idOf(e)).generation or p.generation < old.generation) old
    else { generation: p.generation, count: rs.foldl(if (old.generation == p.generation) old.count else 0, (n, r) => maxInt(n, r.number)) }
  }
  pure def validPacket(p: Packet): bool = p.entries.length() <= 8 and p.entries.foldl({
    ok: true, priorNumber: p.count + 1, priorAge: -1
  }, (x, r) => {
    ok: x.ok and r.number > 0 and r.number < x.priorNumber and r.number <= p.count
      and r.ageMs >= x.priorAge and r.ageMs >= 0 and r.ageMs <= 60000,
    priorNumber: r.number, priorAge: r.ageMs
  }).ok
  pure def expectedHold(a: State, rs: List[Refusal]): { until: int, cause: List[Refusal], startCause: List[Refusal] } = {
    val result = rs.foldl({ reports: a.reports, until: a.until, cause: a.cause, startCause: List() }, (x, r) => {
      val records = x.reports.append(r).select(y => y.at >= a.now - 2 * WINDOW)
      val end = records.foldl(0, (latest, upper) => {
        val minute = records.select(y => y.at <= upper.at and y.at >= upper.at - WINDOW)
        val qualifies = r.at <= upper.at and r.at >= upper.at - WINDOW
          and minute.length() >= 3 and claimsOf(minute).size() >= 2
        if (qualifies and a.interval > 0) maxInt(latest, upper.at + LEASE) else latest
      })
      val trip = end > a.now and end >= x.until
      val cause = records.select(y => y.at <= end - LEASE and y.at >= end - LEASE - WINDOW)
      { reports: records, until: if (trip) end else x.until, cause: if (trip) cause else x.cause,
        startCause: if (trip and x.until <= a.now) cause else x.startCause }
    })
    { until: result.until, cause: result.cause, startCause: result.startCause }
  }
  pure def ghostAfter(a: State, e: str, b: State, g: Ghost): Ghost = {
    val ended = a.until > 0 and not(a.ended) and b.ended
    val base = if (e == "restart") { ...GHOST, rawBurst: g.rawBurst, restartedHold: g.restartedHold or inHold(a) }
      else if (ended) { ...g, endAt: a.until, sinceEnd: 0, heldReleased: 0,
        history: List(), previousRelease: 0, previousPaced: false } else g
    val reservations = b.reservations
    { ...base,
      previousRelease: if (reservations.length() == 0) base.previousRelease else reservations.nth(reservations.length() - 1).at,
      previousPaced: if (reservations.length() == 0) base.previousPaced else {
        val r = reservations.nth(reservations.length() - 1)
        r.at > r.now
      },
      history: reservations.foldl(base.history, (xs, r) => {
        val recent = xs.append(r.at)
        if (recent.length() > 2) recent.slice(1, recent.length()) else recent
      }),
      sinceEnd: if (base.endAt == 0) 0 else base.sinceEnd + b.outs.length(),
      heldReleased: if (base.endAt == 0) 0 else base.heldReleased + b.outs.select(r => b.places.nth(r.id).heldForCapacity).length(),
      zeroReports: base.zeroReports + (if (b.interval == 0) b.delivered.length() else 0),
      exemptRuns: if (inHold(a)) b.runs.foldl(base.exemptRuns, (xs, kind) => xs.union(Set(kind))) else base.exemptRuns,
      heldTurn: base.heldTurn or (Set("tick", "late", "service").contains(e) and a.held and a.until > a.pending
        and not(a.ended) and b.turns > a.turns),
      leftPending: base.leftPending or ((e == "leave0" or e == "leave1") and a.held and a.places.nth(idOf(e)).state == "wait") }
  }
  pure def monitor(a: State, e: str, b: State, g: Ghost, packet: Packet): Set[str] = {
    val id = idOf(e)
    val joined = e == "first" or e == "second" or (e == "worker" and not(a.paused) and a.interval > 0)
    val reused = if (joined) nextId(a) else -1
    val rs = expectedNew(a, e, packet)
    val exp = expectedHold(a, rs)
    val moved = Set("tick", "late", "service").contains(e)
    val ended = a.until > 0 and not(a.ended) and b.ended
    val starts = a.until <= a.now or a.ended
    val shouldStart = isReport(e) and rs.length() > 0 and starts and exp.until > a.now
    val endAt = if (ended) a.until else g.endAt
    val priorOuts = if (ended or e == "restart") 0 else g.sinceEnd
    val spacing = b.reservations.foldl({
      ok: true, previous: if (e == "restart" or ended) 0 else g.previousRelease,
      paced: not(e == "restart" or ended) and g.previousPaced
    }, (x, r) => {
      ok: x.ok and r.at >= r.now and (r.at <= r.now or not(x.paced) or
        (r.at >= x.previous + b.interval and r.at < maxInt(r.now, x.previous) + 2 * b.interval)),
      previous: r.at, paced: r.at > r.now
    })
    val budget = b.reservations.foldl({ ok: true, history: if (e == "restart" or ended) List() else g.history }, (x, r) => {
      val oldest = x.history.length() - b.burst
      val recent = x.history.append(r.at)
      { ok: x.ok and r.at >= r.now and (b.interval == 0 or oldest < 0 or r.at >= x.history.nth(oldest) + b.interval),
        history: if (recent.length() > 2) recent.slice(1, recent.length()) else recent }
    })
    val burst = b.outs.foldl({ ok: true, n: priorOuts }, (x, r) =>
      { ok: x.ok and (endAt == 0 or e == "restart" or r.at >= endAt + x.n * b.interval), n: x.n + 1 })
    val selected = b.outs.select(r => r.turns > 0).foldl({ ok: true, qs: a.queues, firstRun: a.firstRun }, (x, r) => {
      val first = x.qs.nth(1)
      val second = x.qs.nth(0)
      val q = if (first.length() > 0 and (second.length() == 0 or x.firstRun < 3)) 1 else 0
      val line = x.qs.nth(q)
      if (line.length() == 0) { ...x, ok: false }
      else { ok: x.ok and line.nth(0) == r.id and q == r.queue,
        qs: x.qs.replaceAt(q, line.slice(1, line.length())), firstRun: if (q == 1) minInt(x.firstRun + 1, 3) else 0 }
    })
    val activePass = Set("pass", "issue", "free").contains(e)
    val passWaiting = a.waiting + (if (e == "issue") 1 else 0)
    val passFree = a.free + (if (e == "free") 1 else 0)
    val p = a.places.nth(id)
    val markable = p.queue == 0 and p.state == "wait"
    val startLines = b.lines.select(l => l.kind == "start")
    val endLines = b.lines.select(l => l.kind == "end")
    val exempt = e == "controller" or e == "person" or (e == "worker" and a.interval == 0)
    val gateEvent = exempt or e == "worker"
    val pauseHolds = a.paused and e != "controller"
    Set(
      { rule: "limiterKeepsItsBurstAndIdleRules", ok: budget.ok },
      { rule: "threeFromTwoStartsAHold", ok: not(isReport(e) and starts) or b.until == exp.until },
      { rule: "noPacedWakeInAHold", ok: not(inHold(a)) or e == "restart" or
        (b.outs.foldl(true, (ok, r) => ok and r.at >= a.until) and b.reservations.foldl(true, (ok, r) => ok and r.now >= a.until)) },
      { rule: "noAdmissionInAHold", ok:
        b.promoted == b.newWork.select(w => w.kind == "issue").foldl(0, (n, w) => n + w.count)
        and b.entryStarts == b.newWork.select(w => w.kind == "first").foldl(0, (n, w) => n + w.count)
        and (not(inHold(a)) or b.newWork.foldl(true, (ok, w) => ok and w.at >= a.until)) },
      { rule: "theHoldEndsTwoMinutesAfterItsLastTripMinute", ok:
        (e == "restart" or b.until == (if (isReport(e)) exp.until else a.until))
        and (not(ended) or b.now >= a.until)
        and (e != "end-check" or b.ended)
        and (not(moved and a.until > 0 and b.now >= a.until) or b.ended) },
      { rule: "noBurstAtTheEnd", ok: burst.ok and (not(ended and waiting(a) > 0) or
        (b.outs.length() > 0 and b.reservations.length() > 0 and b.outs.nth(0).at == b.reservations.nth(0).now)) },
      { rule: "oneClaimStartsNoHold", ok: not(starts and b.until > a.now and isReport(e)) or claimsOf(exp.cause).size() >= 2 },
      { rule: "rateZeroStartsNoHold", ok: b.interval != 0 or (b.until == 0 and waiting(b) == 0 and not(b.held)) },
      { rule: "theControllerIsNotHeld", ok: not(gateEvent) or (
        if (pauseHolds) b.gateResult == "pause" and b.runs == List() and b.allocated == 0
        else if (exempt) b.gateResult == "ran" and b.runs == List(e) and b.allocated == 0 and b.tat == a.tat and b.queues == a.queues
        else b.allocated == 1 and (if (inHold(a)) b.gateResult == "waiting" and b.runs == List() else true)) },
      { rule: "eachRefusalReachesTheHoldOnce", ok: b.delivered == rs and IDS.forall(i =>
        b.seen.nth(i) == (if (e == "restart") SEEN else if (i == id) expectedSeen(a, e, packet, rs) else a.seen.nth(i))) },
      { rule: "aReleasedPlaceKeepsItsLet", ok: IDS.filter(i => i != reused and not(e == "restart" and a.owedReleases.contains(i))).forall(i =>
        a.places.nth(i).state != "out" or b.places.nth(i) == a.places.nth(i)) },
      { rule: "eachTurnTakesItsShare", ok: e == "restart" or selected.ok },
      { rule: "aWaitingPlaceHasNoToken", ok: not(isPlace(e) or (joined and (inHold(a) or a.held or waiting(a) > 0))) or
        (b.tat == a.tat and b.held == a.held and b.pending == a.pending and b.reservations.length() == 0) },
      { rule: "leaveGivesUpOnlyAWaitingPlace", ok: not(e == "leave0" or e == "leave1") or
        (if (p.state == "wait") b.places.nth(id).state == "gone" and b.places.nth(id).bind == 0 and ahead(b, id) == -1
         else b.places.nth(id) == p) },
      { rule: "bindAndReleaseKeepTheirContract", ok:
        (not(Set("bind0", "bind1", "rebind0", "rebind1", "detach0", "detach1").contains(e)) or
          (b.queryLet == (p.state == "out") and
            (if (p.state == "wait") b.places.nth(id).bind == (if (e == "detach0" or e == "detach1") 0 else if (e == "rebind0" or e == "rebind1") 2 else 1)
             else b.places.nth(id) == p) and
            (p.state != "out" or (b.queryAt == p.at and b.queryTurns == p.turns and b.queryQueue == p.queue))))
        and (not(e == "callback0" or e == "callback1") or b.called == List(a.callbacks.nth(id)))
        and (not(moved or e == "end-check") or b.callbacks == a.callbacks.concat(b.outs.select(r => r.bind != 0))) },
      { rule: "markMovesToTheBackAndKeepsItsWait", ok: not(e == "mark0" or e == "mark1") or
        (b.queryMark == markable and (if (markable)
          b.queues.nth(1) == a.queues.nth(1).append(id) and b.places.nth(id).joined == p.joined and b.places.nth(id).queue == 1
          else b.places.nth(id) == p)) },
      { rule: "theLimiterChargesItsJitter", ok: spacing.ok },
      { rule: "estimatesAndBeforeCountTheHold", ok:
        IDS.forall(i => not(inHold(b) and b.places.nth(i).state == "wait") or estimate(b, i) >= b.until)
        and (not(e == "tick" and b.outs.length() > 0 and (not(a.held) or a.pending >= a.now or not(a.ended) and a.until > 0))
          or b.outs.nth(0).at == estimate(a, b.outs.nth(0).id))
        and (a.until > 0 and not(a.ended) and a.now >= a.until or
          IDS.forall(i => IDS.forall(j => before(a, i, j, true) == (ahead(a, i) >= 0 and ahead(a, j) >= 0 and estimate(a, i) < estimate(a, j))))) },
      { rule: "restartEndsTheInMemoryHold", ok: e != "restart" or
        (b.until == 0 and b.endTimers == List() and b.reports == List() and b.cause == List() and b.plugins == a.plugins
          and b.payloads == a.payloads and b.waiting == a.waiting and b.free == a.free and b.seen == List(SEEN, SEEN)
          and b.owedReleases == a.owedReleases and b.entryOwed == a.entryOwed and b.continuationOwed == a.continuationOwed
          and a.queues.nth(0).concat(a.queues.nth(1)).foldl(true, (ok, i) => ok and Set("out", "wait").contains(b.places.nth(i).state))
          and a.owedReleases.forall(i => Set("out", "wait").contains(b.places.nth(i).state))) },
      { rule: "oneLineAtItsStartAndOneAtItsEnd", ok: startLines.length() == (if (shouldStart) 1 else 0)
        and endLines.length() == (if (ended) 1 else 0)
        and startLines.foldl(true, (ok, l) => ok and l.until == exp.until and l.cause == exp.startCause) },
      { rule: "stateGivesTheHoldItsCauseAndCounts", ok: (not(isReport(e) and b.until > a.now) or b.cause == exp.cause)
        and (not(activePass and inHold(a) and not(a.paused)) or b.heldAdmissions == minInt(passWaiting, passFree))
        and view(b) == (if (inHold(b))
          { until: b.until, cause: b.cause, wakes: IDS.filter(i => b.places.nth(i).state == "wait").size(), admissions: b.heldAdmissions }
          else { until: 0, cause: List(), wakes: 0, admissions: 0 }) },
      { rule: "theEndRunsOneAdmissionPass", ok: (not(ended) or (b.passes == 1 and b.promoted == (if (a.paused) 0 else minInt(a.waiting, a.free))))
        and (not(activePass and not(inHold(a)) and not(a.paused)) or b.promoted == minInt(passWaiting, passFree)) },
      { rule: "entryWorkDistinguishesCapacityFromPause", ok:
        (e != "converge-new" or (b.entryStarts == (if (a.entryOwed and not(a.paused or inHold(a))) 1 else 0)
          and b.entryOwed == (a.entryOwed and (a.paused or inHold(a)))))
        and (e != "converge-existing" or (b.entryContinues == (if (a.continuationOwed and not(a.paused)) 1 else 0)
          and b.continuationOwed == (a.continuationOwed and a.paused)))
        and (e != "settle-existing" or b.slotRestores == (if (a.restoreOwed and not(a.paused)) 1 else 0))
        and (e != "query-entry" or b.entryQuery == (not(a.paused) and (a.continuationOwed or (a.entryOwed and not(inHold(a)))))) },
      { rule: "theReportListKeepsItsBoundAndNumbers", ok: b.payloads.foldl(true, (ok, packets) => ok and packets.foldl(true, (valid, p) => valid and validPacket(p))) }
    ).filter(r => not(r.ok)).map(r => r.rule)
  }
  var s: State
  var ghost: Ghost
  var broken: Set[str]
  var last: str
  var scenario: int
  var pc: int
  pure def initialMonitor(rate: int, burst: int, b: State): Set[str] =
    if (b.burst == maxInt(burst, 1) and b.interval == (if (rate <= 0) 0 else 2)) Set()
    else Set("limiterKeepsItsBurstAndIdleRules")
  action reset(which: int, rate: int, burst: int): bool = all {
    s' = fresh(rate, burst), ghost' = { ...GHOST, rawBurst: burst }, broken' = initialMonitor(rate, burst, fresh(rate, burst)),
    last' = "init", scenario' = which, pc' = 0 }
  // Explicit payload inputs let the unrestricted scheduler deliver delayed/reordered posts.
  // take is the deterministic input helper used by named traces, including the immutable tests.
  action takePacket(e: str, jitter: int, chosen: Packet): bool = {
    val ready = prepare(s, e, jitter)
    val p = incoming(ready, e, chosen)
    val b = effectBody(ready, e, jitter, chosen)
    val prepGhost = if (needsEnd(s, e)) ghostAfter(s, "end-check", ready, ghost) else ghost
    val prepBroken = if (needsEnd(s, e)) monitor(s, "end-check", ready, ghost, PACKET) else Set()
    all {
      canTake(s, e), s' = combined(ready, b), ghost' = ghostAfter(ready, e, b, prepGhost),
      broken' = broken.union(prepBroken).union(monitor(ready, e, b, prepGhost, p)),
      last' = e, scenario' = scenario, pc' = pc + 1
    }
  }
  action take(e: str, jitter: int): bool = takePacket(e, jitter, defaultPacket(s, e))
  action stop = all { s' = s, ghost' = ghost, broken' = broken, last' = last, scenario' = scenario, pc' = pc }
}
