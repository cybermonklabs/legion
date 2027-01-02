/// The publish order of Dispatch's outbox: one owner's events, from their commit to their place in
/// the stream, over two processes that take one hold in turn. README.md says what it assumes of
/// NATS and what it leaves out.
module publish_order {
  const EVENTS: int           // ids 1 to EVENTS, in the order the owner's transactions take them
  const FAULTS: int           // how many faults one run has at most
  const STOPS: int            // how many orderly stops one run has at most
  const SECOND: Set[int]      // the events that also go to the second destination
  const MIN_BATCH: int        // the shortest run that goes as one fast batch
  const EARLIER: Set[str]     // the processes of the build that a release replaces
  const LOOKUP: Set[int]      // the events that a pass's own lookup sends to the second destination at first
  const DESTS: Set[str]       // the keys that a run sends to, TOPIC among them

  pure val TOPIC = "topic"      // the owner's topic, which every event goes to
  pure val SESSION = "session"  // the second destination, whose reader hears the topic too
  pure val WAKE = "wake"        // the topic of an issue that waits for the owner's
  pure val PROCESSES = Set("p1", "p2")

  /// Whether a commit records its event's recipients. The earlier build does not read that record, so the setting stays
  /// off until none of its processes is left.
  pure val RECORDS: bool = EARLIER == Set()

  type Copy = { event: int, to: str }

  /// The stream deduplicates by this id, independently of the event in the payload.
  type Id = { copy: Copy, old: bool, retry: int }

  /// Two copies in the stream whose order is wrong.
  type Pair = { ahead: Copy, behind: Copy }

  /// What one process has under way to one destination: a fast batch, or one publish. The stream
  /// takes its messages in the events' order.
  type Flight = {
    to: str,
    batch: bool,
    old: bool,                // the form of its messages' ids
    retry: int,
    events: Set[int],         // the messages with no answer yet
    arrived: Set[int],        // the messages that reached the stream's leader
    skipped: Set[int],        // the part of arrived whose id it already held: a batch counts them as stored
    open: bool,               // the leader still takes the rest
  }

  type Process = {
    take: int,                // the take of the hold it works under, 0 for none
    waits: bool,              // its take waits for the hold's row
    through: int,             // the highest event id it read after its take, -1 before that read
    sent: Set[int],           // the events it handed to NATS and has not seen marked
    busy: bool,               // it is in a pass; the fields below are the pass's
    due: Set[int],
    recipients: Set[Copy],
    sees: bool,               // it found that the session's person may see the project
    alone: Set[Copy],         // the copies that go one at a time
    todo: str -> Set[int],
    out: str -> Flight,
    handed: Set[int],         // the events of the pass that it handed to NATS
    has: Set[Copy],           // what each event of the pass has reached
    batched: Set[Copy],       // the part of has that a fast batch's answer covered
    fenced: bool,             // a send of it met the hold's deadline
  }

  type Rows = {
    next: int,                // the event whose transaction is open
    committed: Set[int],
    marked: Set[int],         // published_at
    got: Set[Copy],           // published_destinations
    later: Set[int],          // next_attempt_at is still to come
    unrecorded: Set[int],     // events whose commit recorded no recipients
    lookup: Set[int],         // the events that a lookup sends to the second destination now
    wakes: Set[int],          // the events that an issue waits for now
    sees: bool,               // the session's person may see the owner's project now
    unseen: Set[int],         // the events that were marked by a pass that found that this person may not
    selected: Set[Copy],      // the copies of the marked events that the pass that marked each one sent
  }

  var rows: Rows
  var hold: { take: int, live: bool }
  var process: str -> Process
  var stream: List[Id]        // the stream leader's log
  var safe: int               // how many of its messages the stream has committed
  var late: Set[Flight]       // messages in the network that no process waits for any more
  var faults: int             // the faults left
  var stops: int              // the orderly stops left

  pure def none(d: str): Flight =
    { to: d, batch: false, old: true, retry: 0, events: Set(), arrived: Set(), skipped: Set(), open: true }

  pure val IDLE: Process = {
    take: 0, waits: false, through: -1, sent: Set(), busy: false, due: Set(), recipients: Set(), sees: true, alone: Set(),
    todo: DESTS.mapBy(_ => Set()), out: DESTS.mapBy(d => none(d)),
    handed: Set(), has: Set(), batched: Set(), fenced: false,
  }

  pure def first(events: Set[int]): int = events.fold(EVENTS + 1, (a, b) => if (a < b) a else b)
  pure def highest(events: Set[int]): int = events.fold(0, (a, b) => if (a > b) a else b)
  pure def copies(events: Set[int], d: str): Set[Copy] = events.map(e => { event: e, to: d })

  pure def idOf(f: Flight, e: int): Id = { copy: { event: e, to: f.to }, old: f.old, retry: f.retry }
  pure def idsOf(events: Set[int], f: Flight): Set[Id] = events.map(e => idOf(f, e))
  pure def idSet(l: List[Id]): Set[Id] = l.indices().map(i => l[i])

  /// The earlier build does not ask whether the session's person may see the project.
  def finds(p: str): bool = rows.sees or EARLIER.contains(p)

  def goesTo(p: str, e: int, d: str): bool =
    if (d == TOPIC) true
    else if (d == WAKE) rows.wakes.contains(e)
    else if (not(finds(p))) false
    else if (RECORDS and not(EARLIER.contains(p)) and not(rows.unrecorded.contains(e))) SECOND.contains(e)
    else rows.lookup.contains(e)

  def recipientsOf(p: str, events: Set[int]): Set[Copy] =
    DESTS.map(d => copies(events.filter(e => goesTo(p, e, d)), d)).flatten()

  /// The copies that commits recorded.
  def recorded: Set[Copy] =
    if (RECORDS) copies(rows.committed, TOPIC).union(copies(rows.committed.exclude(rows.unrecorded).intersect(SECOND), SESSION))
    else Set()

  pure def allOf(l: List[Copy]): Set[Copy] = l.indices().map(i => l[i])

  def log: List[Copy] = stream.foldl([], (entries, m) => entries.append(m.copy))
  def storedIds: Set[Id] = idSet(stream.slice(0, safe))

  def stored: Set[Copy] = allOf(log.slice(0, safe))
  def holds(q: Process): bool = hold.live and q.take == hold.take
  def mine(p: str): bool = holds(process.get(p))

  // What a process hands to NATS.

  /// Hands off d's next send, if nothing of d is in flight: the run that may go as one fast batch,
  /// or its first event alone. A copy for another key waits until every earlier event that this
  /// pass sends to the topic is stored there. Of a batch, only the first message goes before the
  /// stream answers it.
  pure def handOff(p: Process, d: str): Process = {
    val unsettled = p.todo.get(TOPIC).union(p.out.get(TOPIC).events)
    val ready = p.todo.get(d).filter(e => d == TOPIC or unsettled.forall(x => x >= e))
    val together = ready.filter(e => ready.forall(x => x <= e implies not(p.alone.contains({ event: x, to: d }))))
    val batch = together.size() >= MIN_BATCH
    val goes = if (batch) together else Set(first(ready))
    if (p.out.get(d).events != Set() or ready == Set()) p else {
      ...p,
      todo: p.todo.setBy(d, s => s.exclude(goes)),
      out: p.out.set(d, { ...none(d), batch: batch, events: goes }),
      handed: p.handed.union(Set(first(goes))),
    }
  }

  /// Hands off what can go. Each send first asks the process's own clock for the hold, whose
  /// deadline comes before the row runs out: past it the send fails, and the pass sends nothing more.
  def handOffs(p: Process): Process = {
    val handed = DESTS.exclude(Set(TOPIC)).fold(p.handOff(TOPIC), (q, d) => q.handOff(d))
    if (holds(p) or handed == p) handed else p.fence()
  }

  pure def fence(p: Process): Process = { ...p, fenced: true, todo: DESTS.mapBy(_ => Set()) }

  /// d's first send without an answer failed, and holds back what follows it: the rest of d and,
  /// if it is a topic send, each other copy of a later event.
  pure def failed(p: Process, d: str): Process = {
    val e = first(p.out.get(d).events)
    {
      ...p, out: p.out.set(d, none(d)),
      todo: DESTS.mapBy(k => if (k == d) Set() else if (d == TOPIC) p.todo.get(k).filter(x => x <= e) else p.todo.get(k)),
    }
  }

  /// What can still reach the stream of a flight that its process gives up.
  pure def leftOf(p: Process, d: str): Set[Flight] = {
    val f = p.out.get(d)
    val sent = if (f.batch and f.arrived == Set()) Set(first(f.events)) else f.events
    val left = sent.exclude(f.arrived)
    if (f.open and left != Set()) Set({ ...f, events: left }) else Set()
  }

  // The owner's transactions.

  action commit = all {
    rows.next <= EVENTS,
    rows' = { ...rows, next: rows.next + 1, committed: rows.committed.union(Set(rows.next)) },
    same_process, same_stream, faults' = faults, stops' = stops, hold' = hold,
  }

  /// A commit that records no recipients: the setting is off, or the writer's build knows no such record.
  action commitUnrecorded = all {
    rows.next <= EVENTS,
    rows' = {
      ...rows, next: rows.next + 1, committed: rows.committed.union(Set(rows.next)),
      unrecorded: rows.unrecorded.union(Set(rows.next)),
    },
    same_process, same_stream, faults' = faults, stops' = stops, hold' = hold,
  }

  action changeLookup(events: Set[int]): bool = all {
    events.subseteq(1.to(EVENTS)), events != rows.lookup,
    rows' = { ...rows, lookup: events },
    same_process, same_stream, faults' = faults, stops' = stops, hold' = hold,
  }

  action changeWakes(events: Set[int]): bool = all {
    events.subseteq(1.to(EVENTS)), events != rows.wakes,
    rows' = { ...rows, wakes: events },
    same_process, same_stream, faults' = faults, stops' = stops, hold' = hold,
  }

  action changeAccess = all {
    rows' = { ...rows, sees: not(rows.sees) },
    same_process, same_stream, faults' = faults, stops' = stops, hold' = hold,
  }

  action rollBack = all {
    rows.next <= EVENTS, faults > 0,
    rows' = { ...rows, next: rows.next + 1 },
    same_process, same_stream, faults' = faults - 1, stops' = stops, hold' = hold,
  }

  action same_process = process' = process
  action same_stream = all { stream' = stream, safe' = safe, late' = late }
  action same_rest = all { rows' = rows, same_stream, faults' = faults, stops' = stops, hold' = hold }

  // The hold.

  pure def taker(n: int): Process = { ...IDLE, take: n }

  def waiting: Set[str] = PROCESSES.filter(p => process.get(p).waits)

  /// A process asks for the hold: it takes it if nobody has it, and waits for its row otherwise.
  action ask(p: str): bool = all {
    not(process.get(p).busy), not(mine(p)), waiting == Set(),
    process' = process.set(p, if (hold.live) { ...IDLE, waits: true } else taker(hold.take + 1)),
    hold' = if (hold.live) hold else { take: hold.take + 1, live: true },
    rows' = rows, same_stream, faults' = faults, stops' = stops,
  }

  /// The hold runs out, and a take that waited for its row gets it.
  action runOut(cost: int): bool = all {
    hold.live,
    hold' = if (waiting == Set()) { ...hold, live: false } else { take: hold.take + 1, live: true },
    process' = PROCESSES.mapBy(p => if (waiting.contains(p)) taker(hold.take + 1) else process.get(p)),
    faults' = faults - cost, stops' = stops, rows' = rows, same_stream,
  }

  def orphaned: bool = PROCESSES.forall(p => process.get(p).take != hold.take)

  /// The holder lives, in a pass or between two: it was paused, or its renewals got no answer.
  action lapse = all { not(orphaned), faults > 0, runOut(1) }

  /// Nobody renews the hold of a process that ended, so this always comes.
  action expire = all { orphaned, runOut(0) }

  /// The highest id, read by a statement of its own after the take.
  action readHighest(p: str): bool = all {
    mine(p), process.get(p).through == -1,
    process' = process.setBy(p, q => { ...q, through: highest(rows.committed) }),
    same_rest,
  }

  // A pass.

  def readable: Set[int] = rows.committed.exclude(rows.marked)

  def mayRead(p: str): bool = mine(p) and process.get(p).through >= 0

  /// Reads the owner's unmarked events and hands off what can go at once. An event that is not due
  /// yet holds back each later one from what it still owes, and from everything while it owes the
  /// topic.
  action read(p: str): bool = {
    val q = process.get(p)
    val due = readable.exclude(rows.later)
    val alone = due.filter(e => e <= q.through or q.sent.contains(e))
    def owes(e, d) = goesTo(p, e, d) and not(rows.got.contains({ event: e, to: d }))
    def heldBack(e, d) = readable.intersect(rows.later).exists(x => x < e and (owes(x, d) or owes(x, TOPIC)))
    all {
      mayRead(p), not(q.busy), due != Set(),
      process' = process.set(p, {
        ...q,
        busy: true, due: due, recipients: recipientsOf(p, due), sees: finds(p),
        alone: DESTS.map(d => copies(alone, d)).flatten(),
        todo: DESTS.mapBy(d => due.filter(e => owes(e, d) and not(heldBack(e, d)))),
        has: rows.got.filter(c => due.contains(c.event)),
      }.handOffs()),
      same_rest,
    }
  }

  /// The stream said that it stored d's first open send, or a batch that it skipped it.
  def answered(f: Flight): bool = {
    val e = first(f.events)
    f.skipped.contains(e) or (f.arrived.contains(e) and storedIds.contains(idOf(f, e)))
  }

  /// The pass takes one answer, and hands off at once what it frees.
  action hear(p: str, d: str): bool = {
    val q = process.get(p)
    val f = q.out.get(d)
    val heard = Set(first(f.events))
    val rest = f.events.exclude(heard)
    all {
      answered(f),
      process' = process.set(p, {
        ...q,
        out: q.out.set(d, if (rest == Set()) none(d) else { ...f, events: rest }),
        has: q.has.union(copies(heard, d)),
        batched: if (f.batch) q.batched.union(copies(heard, d)) else q.batched,
      }.handOffs()),
      same_rest,
    }
  }

  /// The pass gives its flight to d up. This is a fault while the leader can still answer it.
  action giveUp(p: str, d: str, after: Process): bool = {
    val f = process.get(p).out.get(d)
    all {
      f.events != Set(), not(f.open) or faults > 0,
      process' = process.set(p, after.handOffs()),
      late' = late.union(process.get(p).leftOf(d)),
      faults' = if (f.open) faults - 1 else faults, stops' = stops,
      rows' = rows, hold' = hold, stream' = stream, safe' = safe,
    }
  }

  /// No answer comes for d's first open send. Later copies stay behind it.
  action noAnswer(p: str, d: str): bool = giveUp(p, d, process.get(p).failed(d))

  /// The stream stopped the batch: its rest goes again in the same pass, one event at a time. The
  /// leader that follows a lost one says so only if it holds a message of the batch.
  action stop(p: str, d: str): bool = {
    val q = process.get(p)
    val f = q.out.get(d)
    all {
      f.batch, f.open or f.arrived.exists(e => not(f.skipped.contains(e))),
      giveUp(p, d, {
        ...q, alone: q.alone.union(copies(f.events, d)), out: q.out.set(d, none(d)),
        todo: q.todo.setBy(d, s => s.union(f.events)),
      }),
    }
  }

  def finished(q: Process): bool =
    q.busy and DESTS.forall(d => q.todo.get(d) == Set() and q.out.get(d).events == Set())

  pure def passOver(q: Process, sent: Set[int]): Process =
    { ...IDLE, take: q.take, through: q.through, sent: sent }

  /// The next message of d's batch met the hold's deadline.
  action fenceBatch(p: str, d: str): bool = {
    val q = process.get(p)
    all {
      not(holds(q)), q.out.get(d).batch, canArrive(q.out.get(d)),
      process' = process.set(p, { ...q, out: q.out.set(d, none(d)) }.fence()),
      late' = late.union(q.leftOf(d)),
      rows' = rows, hold' = hold, stream' = stream, safe' = safe, faults' = faults, stops' = stops,
    }
  }

  /// The copies that a record of p's pass counts as sent. What a fast batch's answer covered counts
  /// only while this take has the hold, and a pass with a send that met the deadline records nothing.
  def counted(p: str): Set[Copy] = {
    val q = process.get(p)
    if (q.fenced) Set() else if (mine(p)) q.has else q.has.exclude(q.batched)
  }

  def recipientsIn(p: str, events: Set[int]): Set[Copy] =
    process.get(p).recipients.filter(c => events.contains(c.event))

  /// The events of p's pass that counts has at each destination that the pass sends them to.
  def complete(p: str, counts: Set[Copy]): Set[int] =
    process.get(p).due.filter(e => recipientsIn(p, Set(e)).subseteq(counts))

  /// Marks each event that reached all its destinations and puts the others off. A record that
  /// finds the hold gone ends the process's turn.
  action record(p: str): bool = {
    val q = process.get(p)
    val counts = counted(p)
    val marks = complete(p, counts)
    all {
      finished(q),
      rows' = {
        ...rows,
        marked: rows.marked.union(marks), got: rows.got.union(counts),
        selected: rows.selected.union(recipientsIn(p, marks)),
        unseen: if (q.sees) rows.unseen else rows.unseen.union(marks),
        later: (if (mine(p)) rows.later.union(q.due) else rows.later).exclude(marks),
      },
      process' = process.set(p, if (mine(p)) q.passOver(q.sent.union(q.handed).exclude(marks)) else IDLE),
      same_stream, faults' = faults, stops' = stops, hold' = hold,
    }
  }

  action recordFails(p: str): bool = {
    val q = process.get(p)
    all {
      finished(q), not(q.fenced), faults > 0,
      process' = process.set(p, q.passOver(q.sent.union(q.handed))),
      rows' = rows, same_stream, faults' = faults - 1, stops' = stops, hold' = hold,
    }
  }

  action comeDue = all {
    rows.later != Set(),
    rows' = { ...rows, later: Set() },
    same_process, same_stream, faults' = faults, stops' = stops, hold' = hold,
  }

  /// The process ends, in a pass or between two, and another starts in its place. What it handed to
  /// NATS can still land.
  action kill(p: str): bool = all {
    faults > 0, process.get(p).take > 0,
    late' = late.union(DESTS.map(d => process.get(p).leftOf(d)).flatten()),
    process' = process.set(p, IDLE),
    faults' = faults - 1, stops' = stops, rows' = rows, hold' = hold, stream' = stream, safe' = safe,
  }

  /// The events that the record of a stopped pass can put off: each one with no copy left to send or
  /// to hear of that did not reach all its destinations. The outbox puts such an event off after a
  /// failed send, and lets it go if it waited for a send that the stop cut off. The model does not
  /// follow which send an event waited for, so it allows both.
  def mayPutOff(p: str): Set[int] = {
    val q = process.get(p)
    val open = DESTS.map(d => q.todo.get(d).union(q.out.get(d).events)).flatten()
    if (mine(p)) q.due.exclude(open).exclude(complete(p, counted(p))) else Set()
  }

  /// The process stops in order, in a pass or between two, and another starts in its place. It
  /// hands off nothing more, records what NATS answered, lets every other event of the pass go and
  /// gives the hold up, which the next take gets at once. What it handed to NATS can still land.
  /// The holder's stop beside a take that waits for its row is left out: that take gets the hold as
  /// if it had asked after the stop, so it reaches no other state.
  action shutDown(p: str, putOff: Set[int]): bool = {
    val q = process.get(p)
    val counts = counted(p)
    val marks = complete(p, counts)
    all {
      stops > 0, q.take > 0, mine(p) implies waiting == Set(), putOff.subseteq(mayPutOff(p)),
      rows' = {
        ...rows,
        marked: rows.marked.union(marks), got: rows.got.union(counts),
        selected: rows.selected.union(recipientsIn(p, marks)),
        unseen: if (q.sees) rows.unseen else rows.unseen.union(marks),
        later: rows.later.union(putOff).exclude(marks),
      },
      hold' = if (mine(p)) { ...hold, live: false } else hold,
      late' = late.union(DESTS.map(d => q.leftOf(d)).flatten()),
      process' = process.set(p, IDLE),
      stops' = stops - 1, faults' = faults, stream' = stream, safe' = safe,
    }
  }

  // The stream.

  pure def appended(l: List[Id], m: Id): List[Id] = if (idSet(l).contains(m)) l else l.append(m)

  def canArrive(f: Flight): bool = f.open and not(f.events.subseteq(f.arrived))

  def landed(f: Flight): Flight = {
    val e = Set(first(f.events.exclude(f.arrived)))
    val known = idsOf(e, f).subseteq(idSet(stream))
    { ...f, arrived: f.arrived.union(e), skipped: if (f.batch and known) f.skipped.union(e) else f.skipped }
  }

  /// Whether a reader that gets a first gets b out of place: b is not later than a at one
  /// destination, or b is an earlier event on the topic and a went to another key.
  pure def inverted(a: Copy, b: Copy): bool = or {
    a.to == b.to and a.event >= b.event,
    a.to != TOPIC and b.to == TOPIC and a.event > b.event,
  }

  /// The next message of a flight reaches the stream's leader, which appends it unless it holds its
  /// id already. If that copy is not committed yet, a single publish is refused, so its send fails;
  /// a fast batch counts it as stored.
  action arrive(p: str, d: str): bool = {
    val q = process.get(p)
    val f = q.out.get(d)
    val id = idOf(f, first(f.events.exclude(f.arrived)))
    val refused = not(f.batch) and idSet(stream).contains(id) and not(storedIds.contains(id))
    all {
      canArrive(f),
      stream' = stream.appended(id),
      process' = process.set(p, if (refused) q.failed(d).handOffs() else {
        ...q, out: q.out.set(d, landed(f)), handed: if (f.batch) q.handed.union(f.events) else q.handed,
      }),
      rows' = rows, safe' = safe, late' = late, faults' = faults, stops' = stops, hold' = hold,
    }
  }

  pure def pending(flights: Set[Flight], committed: Set[Id]): Set[Flight] =
    flights.filter(f => not(idsOf(f.events, f).subseteq(committed)))

  action arriveLate(f: Flight): bool = {
    val e = first(f.events)
    all {
      stream' = stream.appended(idOf(f, e)),
      late' = late.exclude(Set(f)).union(pending(Set({ ...landed(f), events: f.events.exclude(Set(e)) }), storedIds)),
      rows' = rows, same_process, safe' = safe, faults' = faults, stops' = stops, hold' = hold,
    }
  }

  /// Enough of the stream's servers hold the log.
  action replicate = all {
    safe < log.length(),
    safe' = log.length(),
    late' = late.pending(idSet(stream)),
    rows' = rows, same_process, stream' = stream, faults' = faults, stops' = stops, hold' = hold,
  }

  /// Whether the next leader knows nothing of the last message of f that arrived. It knows of a
  /// batch the last message that it holds for it, and takes only the message after that one.
  def cutOff(f: Flight): bool =
    f.arrived != Set() and (f.skipped.contains(highest(f.arrived))
      or not(storedIds.contains(idOf(f, highest(f.arrived)))))

  def afterTheLoss(f: Flight): Flight = if (not(cutOff(f))) f else {
    ...f, open: false,
    arrived: f.arrived.filter(e => f.skipped.contains(e) or storedIds.contains(idOf(f, e))),
  }

  /// The stream loses its leader, and with it what was not committed.
  action loseLeader = all {
    safe < log.length(), faults > 0,
    stream' = stream.slice(0, safe),
    process' = PROCESSES.mapBy(p => {
      ...process.get(p), out: DESTS.mapBy(d => afterTheLoss(process.get(p).out.get(d))),
    }),
    late' = late.filter(f => not(cutOff(f))),
    faults' = faults - 1, stops' = stops, rows' = rows, safe' = safe, hold' = hold,
  }

  /// One process has the hold, and the table is empty.
  action init = all {
    rows' = {
      next: 1, committed: Set(), marked: Set(), got: Set(), later: Set(),
      unrecorded: Set(), lookup: LOOKUP, wakes: Set(), sees: true, unseen: Set(), selected: Set(),
    },
    hold' = { take: 1, live: true },
    process' = PROCESSES.mapBy(p => if (p == "p1") { ...IDLE, take: 1, through: 0 } else IDLE),
    stream' = [], safe' = 0, late' = Set(), faults' = FAULTS, stops' = STOPS,
  }

  action step = {
    nondet p = PROCESSES.oneOf()
    nondet d = DESTS.oneOf()
    any {
      commit, rollBack, comeDue, lapse, expire, replicate, loseLeader,
      ask(p), readHighest(p), read(p), record(p), recordFails(p), kill(p),
      arrive(p, d), hear(p, d), noAnswer(p, d), stop(p, d), fenceBatch(p, d),
      all { late != Set(), nondet f = late.oneOf() arriveLate(f) },
      all { stops > 0, nondet putOff = mayPutOff(p).powerset().oneOf() shutDown(p, putOff) },
    }
  }

  /// p1 goes straight to the end with no fault, for the witnesses that random steps can miss.
  action straightOn = {
    val q = process.get("p1")
    if (rows.next <= EVENTS) commit
    else if (not(q.busy)) read("p1")
    else if (canArrive(q.out.get(TOPIC))) arrive("p1", TOPIC)
    else if (canArrive(q.out.get(SESSION))) arrive("p1", SESSION)
    else if (safe < log.length()) replicate
    else if (answered(q.out.get(TOPIC))) hear("p1", TOPIC)
    else if (answered(q.out.get(SESSION))) hear("p1", SESSION)
    else record("p1")
  }

  // The properties.

  val onlyCommitted = allOf(log).forall(c => rows.committed.contains(c.event))

  pure def inversions(l: List[Copy]): Set[Pair] =
    l.indices().map(j => l.indices().filter(i => i < j and inverted(l[i], l[j]))
      .map(i => { ahead: l[i], behind: l[j] })).flatten()

  def outOfPlace: Set[Pair] = inversions(log.slice(0, safe))

  val once = log.slice(0, safe).length() == stored.size()

  /// Each destination holds each event once within the stream's duplicate window, and in the owner's
  /// order. The model has no time, so its stream never forgets a message id.
  val inOrder = outOfPlace.forall(x => x.ahead.to != x.behind.to)

  /// The session, which reads both subjects, hears no event before an earlier one, and no other
  /// key holds an event before the topic holds each earlier one.
  val sessionInOrder = outOfPlace.forall(x => x.ahead.to == x.behind.to)

  /// Both.
  val strictOrder = outOfPlace == Set()

  /// Nothing sends a marked event again, so by then the stream holds each copy that the commit
  /// recorded and each one that the pass that marked it chose. A recorded copy for the session is
  /// not owed if that pass found that the session's person may not see the project.
  val nothingLost =
    recorded.exclude(copies(rows.unseen, SESSION)).union(rows.selected).filter(c => rows.marked.contains(c.event)).subseteq(stored)

  /// Every event is committed or rolled back, and each committed one is marked.
  val published = rows.next > EVENTS and rows.committed == rows.marked

  val sessionBatch = PROCESSES.exists(p => process.get(p).out.get(SESSION).batch)

  val vars = (rows, hold, process, stream, safe, late, faults, stops)

  /// Every committed event is published in the end, if each step that is no fault comes in time.
  temporal everyEventPublished = and {
    weakFair(commit, vars), weakFair(comeDue, vars), weakFair(replicate, vars), weakFair(expire, vars),
    PROCESSES.forall(p => and {
      weakFair(ask(p), vars), weakFair(readHighest(p), vars), weakFair(read(p), vars), weakFair(record(p), vars),
      DESTS.forall(d => and {
        weakFair(arrive(p, d), vars), weakFair(hear(p, d), vars), weakFair(noAnswer(p, d), vars),
      }),
    }),
  } implies eventually(published)
}

/// Three events that all go to the session too: the fewest that make a fast batch of its copies.
module publish_order_ci {
  import publish_order(EVENTS = 3, FAULTS = 2, STOPS = 1, SECOND = Set(1, 2, 3), MIN_BATCH = 2, EARLIER = Set(), LOOKUP = Set(1, 2, 3), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val inOrder = M::inOrder
  val sessionInOrder = M::sessionInOrder
  val nothingLost = M::nothingLost
  val published = M::published
  val sessionBatch = M::sessionBatch
}

/// The witnesses of publish_order_ci: every event is published, by way of a batch for the session.
module publish_order_ci_straight {
  import publish_order(EVENTS = 3, FAULTS = 2, STOPS = 1, SECOND = Set(1, 2, 3), MIN_BATCH = 2, EARLIER = Set(), LOOKUP = Set(1, 2, 3), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = if (M::published) M::step else M::straightOn
  val published = M::published
  val sessionBatch = M::sessionBatch
}

/// Two faults, such as a hold that runs out and a lost leader, and a process that stops in order.
module publish_order_deep {
  import publish_order(EVENTS = 2, FAULTS = 2, STOPS = 1, SECOND = Set(2), MIN_BATCH = 2, EARLIER = Set(), LOOKUP = Set(2), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val inOrder = M::inOrder
  val sessionInOrder = M::sessionInOrder
  val nothingLost = M::nothingLost
  val published = M::published
}

/// One fault of any kind.
module publish_order_small {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 0, SECOND = Set(2), MIN_BATCH = 2, EARLIER = Set(), LOOKUP = Set(2), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val strictOrder = M::strictOrder
  val nothingLost = M::nothingLost
  val published = M::published
  temporal everyEventPublished = M::everyEventPublished
}

/// The same with an orderly stop, for the property that every event is published in the end.
module publish_order_small_stop {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 1, SECOND = Set(2), MIN_BATCH = 2, EARLIER = Set(), LOOKUP = Set(2), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
  temporal everyEventPublished = M::everyEventPublished
}

module publish_order_small_deep {
  import publish_order(EVENTS = 3, FAULTS = 1, STOPS = 1, SECOND = Set(2, 3), MIN_BATCH = 2, EARLIER = Set(), LOOKUP = Set(2, 3), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val strictOrder = M::strictOrder
  val nothingLost = M::nothingLost
  val published = M::published
}

/// A release: p1 runs the earlier build and p2 the new one. A commit would record the session for both events, and a
/// lookup finds it for the second alone.
module publish_order_release {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 0, SECOND = Set(1, 2), MIN_BATCH = 2, EARLIER = Set("p1"), LOOKUP = Set(2), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val strictOrder = M::strictOrder
  val nothingLost = M::nothingLost
  val published = M::published
}

module publish_order_release_deep {
  import publish_order(EVENTS = 2, FAULTS = 2, STOPS = 0, SECOND = Set(1, 2), MIN_BATCH = 2, EARLIER = Set("p1"), LOOKUP = Set(2), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val strictOrder = M::strictOrder
  val nothingLost = M::nothingLost
  val published = M::published
}

/// The same release, in which a process can also stop in order and hand over.
module publish_order_handover {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 1, SECOND = Set(1, 2), MIN_BATCH = 2, EARLIER = Set("p1"), LOOKUP = Set(2), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val strictOrder = M::strictOrder
  val nothingLost = M::nothingLost
  val published = M::published
}

/// What publish_order_handover must reach: p1 publishes both events.
module publish_order_handover_straight {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 1, SECOND = Set(1, 2), MIN_BATCH = 2, EARLIER = Set("p1"), LOOKUP = Set(2), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = if (M::published) M::step else M::straightOn
  val published = M::published
}

/// The outbox as it is built, whose shortest batch has three sends.
module publish_order_replay {
  import publish_order(EVENTS = 5, FAULTS = 4, STOPS = 0, SECOND = Set(2, 3, 4, 5), MIN_BATCH = 3, EARLIER = Set(), LOOKUP = Set(2, 3, 4, 5), DESTS = Set("topic", "session")) as M
  action init = M::init
  action step = M::step
}

/// Random steps seldom make a fast batch for the session. This goes straight to one, and then on at
/// random: one pass reads all five events, and the topic's answers for the first four come before
/// the session's first.
module publish_order_session_replay {
  import publish_order(EVENTS = 5, FAULTS = 4, STOPS = 0, SECOND = Set(2, 3, 4, 5), MIN_BATCH = 3, EARLIER = Set(), LOOKUP = Set(2, 3, 4, 5), DESTS = Set("topic", "session")) as M
  action init = M::init

  action towardsTheBatch = {
    val q = M::process.get("p1")
    val topic = q.out.get(M::TOPIC)
    val session = q.out.get(M::SESSION)
    if (M::rows.next <= 5) M::commit
    else if (not(q.busy)) M::read("p1")
    else if (topic.arrived.size() < 4) M::arrive("p1", M::TOPIC)
    else if (M::canArrive(session)) M::arrive("p1", M::SESSION)
    else if (M::safe < M::log.length()) M::replicate
    else if (topic.events.contains(4)) M::hear("p1", M::TOPIC)
    else M::hear("p1", M::SESSION)
  }

  action step =
    if (M::faults == 4 and not(M::sessionBatch) and not(M::allOf(M::log).contains({ event: 3, to: M::SESSION })))
      towardsTheBatch
    else M::step
}

/// Through the faults that the replay must hold, and then on at random with two more left. p1 is killed between two passes,
/// and p2 waits for its hold. p2's batch is stopped, a publish is refused beside an uncommitted copy of that batch, another
/// has no answer, and the record fails. p2 loses the hold in its next pass, p1 loses it between two, and p2 is killed in one.
module publish_order_fault_replay {
  import publish_order(EVENTS = 5, FAULTS = 12, STOPS = 0, SECOND = Set(2, 3, 4, 5), MIN_BATCH = 3, EARLIER = Set(), LOOKUP = Set(2, 3, 4, 5), DESTS = Set("topic", "session")) as M
  var at: int
  action init = all { M::init, at' = 0 }

  action takesOver =
    if (at == 0) M::kill("p1")
    else if (at == 1) M::ask("p2")
    else if (at == 2) M::expire
    else if (at == 3) M::rollBack
    else M::readHighest("p2")

  action batchStops =
    if (at <= 7) M::commit
    else if (at == 8) M::read("p2")
    else if (at == 9) M::arrive("p2", M::TOPIC)
    else if (at == 10) M::replicate
    else if (at == 11) M::stop("p2", M::TOPIC)
    else if (at == 12) M::arrive("p2", M::TOPIC)
    else if (at == 13) M::hear("p2", M::TOPIC)
    else { nondet f = M::late.oneOf() M::arriveLate(f) }

  action nothingIsRecorded =
    if (at == 15) M::arrive("p2", M::TOPIC)
    else if (at == 16) M::arrive("p2", M::SESSION)
    else if (at == 17) M::replicate
    else if (at == 18) M::hear("p2", M::SESSION)
    else if (at == 19) M::noAnswer("p2", M::SESSION)
    else M::recordFails("p2")

  action holdLostInAPass =
    if (at == 21) M::read("p2")
    else if (at == 22) M::lapse
    else if (at == 23) M::noAnswer("p2", M::TOPIC)
    else if (at == 24) M::noAnswer("p2", M::SESSION)
    else M::record("p2")

  action holdLostBetweenPasses =
    if (at == 26) M::ask("p1")
    else if (at == 27) M::lapse
    else if (at == 28) M::ask("p2")
    else if (at == 29) M::readHighest("p2")
    else if (at == 30) M::read("p2")
    else M::kill("p2")

  action throughTheFaults =
    if (at < 5) takesOver
    else if (at < 15) batchStops
    else if (at < 21) nothingIsRecorded
    else if (at < 26) holdLostInAPass
    else if (at < 32) holdLostBetweenPasses
    else M::step

  action step = all { throughTheFaults, at' = at + 1 }
}

/// Two passes whose sends meet the hold's deadline, and then on at random. p1's batch stops on its way, with its first
/// message stored. p2's topic send of the third event fails while its session copy of the second is in flight, which the
/// stream then stores and nothing records.
module publish_order_deadline_replay {
  import publish_order(EVENTS = 5, FAULTS = 4, STOPS = 0, SECOND = Set(2, 3, 4, 5), MIN_BATCH = 3, EARLIER = Set(), LOOKUP = Set(2, 3, 4, 5), DESTS = Set("topic", "session")) as M
  var at: int
  action init = all { M::init, at' = 0 }

  action batchMeetsTheDeadline =
    if (at < 3) M::commit
    else if (at == 3) M::read("p1")
    else if (at == 4) M::arrive("p1", M::TOPIC)
    else if (at == 5) M::lapse
    else if (at == 6) M::fenceBatch("p1", M::TOPIC)
    else M::record("p1")

  action sendMeetsTheDeadline =
    if (at == 8) M::ask("p2")
    else if (at == 9) M::readHighest("p2")
    else if (at == 10) M::read("p2")
    else if (at == 11) M::replicate
    else if (at == 12) M::arrive("p2", M::TOPIC)
    else if (at == 13) M::hear("p2", M::TOPIC)
    else if (at == 14) M::lapse
    else if (at == 15) M::arrive("p2", M::TOPIC)
    else if (at == 16) M::arrive("p2", M::SESSION)
    else if (at == 17) M::replicate
    else if (at == 18) M::hear("p2", M::TOPIC)
    else if (at == 19) M::hear("p2", M::SESSION)
    else M::record("p2")

  action takesOver =
    if (at == 21) M::ask("p1")
    else if (at == 22) M::readHighest("p1")
    else M::read("p1")

  action step = all {
    if (at < 8) batchMeetsTheDeadline else if (at < 21) sendMeetsTheDeadline else if (at < 24) takesOver else M::step,
    at' = at + 1,
  }
}

/// A stop between passes, a stop with open sends and a failed send before a third stop. The last
/// pass leaves the failed session copy backed off and the topic copy cut off by the stop due at once.
module publish_order_stop_replay {
  import publish_order(EVENTS = 5, FAULTS = 4, STOPS = 4, SECOND = Set(2, 3, 4, 5), MIN_BATCH = 3, EARLIER = Set(), LOOKUP = Set(2, 3, 4, 5), DESTS = Set("topic", "session")) as M
  action init = M::init

  action throughTheStops = {
    val p = if (M::stops > 2) "p1" else "p2"
    val e = if (p == "p1") 1 else 2
    val q = M::process.get(p)
    val topic = q.out.get(M::TOPIC)
    if (M::stops == 4) M::shutDown("p1", Set())
    else if (q.take == 0) M::ask(p)
    else if (q.through < 0) M::readHighest(p)
    else if (M::rows.next <= 3) M::commit
    else if (not(q.busy)) M::read(p)
    else if (p == "p2" and M::log.length() == 1) { nondet f = M::late.oneOf() M::arriveLate(f) }
    else if (M::safe < M::log.length()) M::replicate
    else if (topic.events.contains(e) and topic.arrived == Set()) M::arrive(p, M::TOPIC)
    else if (topic.events.contains(e)) M::hear(p, M::TOPIC)
    else if (p == "p1") M::shutDown("p1", Set())
    else if (M::faults == 4) M::noAnswer("p2", M::SESSION)
    else M::shutDown("p2", Set(2))
  }

  action step = if (M::stops > 1) throughTheStops else M::step
}

/// Recipients that no commit recorded, so that each pass looks them up again, beside a wake for the first event's waiting
/// issue and the access of the session's person to the project. All three can change between two passes.
module publish_order_lookup {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 0, SECOND = Set(2), MIN_BATCH = 3, EARLIER = Set(), LOOKUP = Set(2), DESTS = Set("topic", "session", "wake")) as M
  action init = M::init
  action step = any {
    M::commitUnrecorded,
    all { M::rows.next > 2, M::changeLookup(Set(1, 2)) },
    all { M::rows.committed != Set(), M::changeWakes(Set(1)) },
    all { M::rows.wakes != Set(), M::changeWakes(Set()) },
    all { M::rows.committed != Set(), M::changeAccess },
    M::step,
  }
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val inOrder = M::inOrder
  val sessionInOrder = M::sessionInOrder
  val nothingLost = M::nothingLost
}

/// Straight to the order that a lookup breaks: p1 sends the second event's session copy and is killed before its record,
/// and p2's lookup then finds the session for the first event too.
module publish_order_lookup_straight {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 0, SECOND = Set(2), MIN_BATCH = 3, EARLIER = Set(), LOOKUP = Set(2), DESTS = Set("topic", "session", "wake")) as M
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at < 2) M::commitUnrecorded
    else if (at == 2) M::read("p1")
    else if (at == 3) M::arrive("p1", M::TOPIC)
    else if (at == 4) M::replicate
    else if (at == 5) M::hear("p1", M::TOPIC)
    else if (at == 6) M::arrive("p1", M::TOPIC)
    else if (at == 7) M::arrive("p1", M::SESSION)
    else if (at == 8) M::replicate
    else if (at == 9) M::kill("p1")
    else if (at == 10) M::expire
    else if (at == 11) M::changeLookup(Set(1, 2))
    else if (at == 12) M::ask("p2")
    else if (at == 13) M::readHighest("p2")
    else if (at == 14) M::read("p2")
    else if (at == 15) M::arrive("p2", M::SESSION)
    else if (at == 16) M::replicate
    else M::step
  action step = all { path, at' = at + 1 }
  val inOrder = M::inOrder
}
