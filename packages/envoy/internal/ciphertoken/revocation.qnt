// The revocation bound as a bounded Quint simulation, not an exhaustive proof.
//
// Three holders keep a broker answer about one access token, and the airlock serves one grant.
// One step is one second of the commit clock, the broker's and the primary database's time. In
// each second every holder's own monotonic clock moves, each answer on its way may arrive, each
// holder asks the broker or admits a request, the airlock decides one request, and the
// revocation of the token and the grant may commit. README.md says what the model leaves out and
// how revocation_model_test.go replays it against the actual verifier.
module revocationRules {
  pure val MAX_VALID = 6
  pure val MAX_ACCEPTED_VALID = 8
  // MAX_FLIGHT is the longest an answer takes on its way, in whole seconds: under the 5-second
  // window ciphertoken gives one introspection (introspectTimeout).
  pure val MAX_FLIGHT = 4
  // SKEW is how far a holder's clock may read from the commit clock, in either direction.
  pure val SKEW = 1
  // BOUND is the revocation bound: no holder admits a revoked credential later than this many
  // seconds after its commit.
  pure val BOUND = 10
  // RENEW_EVERY is the batch renewer's period on its own clock.
  pure val RENEW_EVERY = 4

  // A holder counts an answer's validity from its own send of the introspection (FROM_SEND), as
  // ciphertoken and the batch renewer do. FROM_ANSWER is the mutant that counts from the
  // answer's arrival.
  pure val FROM_SEND = "send"
  pure val FROM_ANSWER = "answer"

  // DISPATCH and LISTENER are two ciphertoken.Verifier holders, Dispatch's and the Envoy
  // listener's. RENEWER is a batch renewer of POST /v1/oauth/introspect/batch.
  pure val DISPATCH = "dispatch"
  pure val LISTENER = "listener"
  pure val RENEWER = "batch"
  pure val HOLDERS = Set(DISPATCH, LISTENER, RENEWER)
  pure val FLIGHTS = 1.to(MAX_FLIGHT)

  // A Flight is an introspection a holder sent: its clock reading and the commit clock's second
  // at the send, the answer the broker wrote from the primary at that second, and the second the
  // answer reaches the holder.
  type Flight = {
    sentClock: int,
    sentAt: int,
    active: bool,
    validFor: int,
    arrivesAt: int
  }

  // A Holder is one holder's state after a second: its clock, the answer on its way, the answer it
  // keeps and that answer's deadline on its clock, and what it did in that second.
  type Holder = {
    clock: int,
    flying: bool,
    flight: Flight,
    held: bool,
    deadline: int,
    sent: bool,
    arrived: bool,
    accepted: bool,
    swept: bool
  }

  pure val NO_FLIGHT: Flight = { sentClock: 0, sentAt: 0, active: false, validFor: 0, arrivesAt: -1 }
  pure val IDLE: Holder = {
    clock: 0,
    flying: false,
    flight: NO_FLIGHT,
    held: false,
    deadline: 0,
    sent: false,
    arrived: false,
    accepted: false,
    swept: false
  }

  // now is the commit clock in seconds. revokedAt is the second the revocation committed, -1
  // before it. grantLive is the grant's state on the primary. airlockAccepted is whether the
  // airlock admitted this second's request. reconcilerRunning is whether the sweep still runs.
  // rule is where every holder counts an answer's validity from.
  var now: int
  var revokedAt: int
  var grantLive: bool
  var airlockAccepted: bool
  var reconcilerRunning: bool
  var holders: str -> Holder
  var rule: str

  action initWith(r: str): bool = all {
    now' = 0,
    revokedAt' = -1,
    grantLive' = true,
    airlockAccepted' = false,
    reconcilerRunning' = true,
    holders' = HOLDERS.mapBy(h => IDLE),
    rule' = r,
  }

  // advances is each amount a holder's clock may move in the commit clock's next second: never
  // back, and to a reading within SKEW of the commit clock's.
  pure def advances(commitClock: int, clock: int): Set[int] =
    (commitClock + 1 - clock - SKEW).to(commitClock + 1 - clock + SKEW).filter(k => k >= 0)

  // flightOf is an introspection sent at clock and second at, whose answer the broker writes from
  // the primary as it stands then, and which arrives delay seconds later.
  pure def flightOf(clock: int, at: int, live: bool, delay: int): Flight = {
    sentClock: clock,
    sentAt: at,
    active: live,
    validFor: if (live) (if (at % 2 == 0) MAX_ACCEPTED_VALID else MAX_VALID) else 0,
    arrivesAt: at + delay
  }

  pure def usable(f: Flight): int = if (f.validFor < MAX_VALID) f.validFor else MAX_VALID

  pure def deadlineOf(r: str, f: Flight, clock: int): int =
    if (r == FROM_ANSWER) clock + usable(f) else f.sentClock + usable(f)

  // verifierSecond is one second of a ciphertoken.Verifier holder. It makes one request a second.
  // A request waits on the introspection it started, and is decided when the answer arrives: it is
  // admitted while the clock is before the answer's deadline, and the answer is kept until then.
  // A request that finds a kept answer before its deadline is admitted from the cache. Any other
  // request sends a new introspection. A running reconciler evicts a kept answer once the
  // revocation has committed. It never touches an answer on its way.
  pure def verifierSecond(h: Holder, r: str, at: int, advance: int, delay: int, live: bool, sweeping: bool): Holder = {
    val clock = h.clock + advance
    val arriving = h.flying and h.flight.arrivesAt == at
    val arrivedDeadline = deadlineOf(r, h.flight, clock)
    val keeps = arriving and h.flight.active and clock < arrivedDeadline
    val heldBefore = if (arriving) keeps else h.held
    val deadline = if (keeps) arrivedDeadline else h.deadline
    val swept = sweeping and heldBefore
    val held = heldBefore and not(swept)
    val probes = not(h.flying)
    val hit = probes and held and clock < deadline
    val sends = probes and not(hit)
    {
      clock: clock,
      flying: sends or (h.flying and not(arriving)),
      flight: if (sends) flightOf(clock, at, live, delay) else h.flight,
      held: held and not(sends),
      deadline: deadline,
      sent: sends,
      arrived: arriving,
      accepted: keeps or hit,
      swept: swept
    }
  }

  // renewerSecond is one second of the batch renewer. It admits a request in every second it keeps
  // an answer before its deadline, whatever is on its way. An arriving live answer replaces the
  // kept one, and an arriving refusal drops it. It renews every RENEW_EVERY seconds of its clock,
  // and at once when it keeps no live answer, one call at a time.
  pure def renewerSecond(h: Holder, r: str, at: int, advance: int, delay: int, live: bool, sweeping: bool): Holder = {
    val clock = h.clock + advance
    val arriving = h.flying and h.flight.arrivesAt == at
    val arrivedDeadline = deadlineOf(r, h.flight, clock)
    val replaces = arriving and h.flight.active and clock < arrivedDeadline
    val drops = arriving and not(h.flight.active)
    val heldBefore = if (replaces) true else if (drops) false else h.held
    val deadline = if (replaces) arrivedDeadline else h.deadline
    val swept = sweeping and heldBefore
    val held = heldBefore and not(swept)
    val accepted = held and clock < deadline
    val flying = h.flying and not(arriving)
    val due = not(accepted) or clock >= h.flight.sentClock + RENEW_EVERY
    val sends = not(flying) and due
    {
      clock: clock,
      flying: flying or sends,
      flight: if (sends) flightOf(clock, at, live, delay) else h.flight,
      held: held,
      deadline: deadline,
      sent: sends,
      arrived: arriving,
      accepted: accepted,
      swept: swept
    }
  }

  // step is one second. Every holder acts on the primary as it stood at the second's start. The
  // airlock's request reads the grant on the primary. The revocation of the token and the grant
  // commits after them, and only in a second in which a holder sent an introspection, so the
  // answer the broker wrote for that send is live and still on its way: a commit in any other
  // second gives every holder the same answers as one at the last send before it, and the bound
  // counted from that earlier second is the stricter. The reconciler may stop in any second, for
  // good.
  action stepWith(dispatchAdvance: int, listenerAdvance: int, renewerAdvance: int,
    dispatchDelay: int, listenerDelay: int, renewerDelay: int, commits: bool, stops: bool): bool = {
    val at = now + 1
    val revoked = revokedAt >= 0
    val live = not(revoked)
    val running = reconcilerRunning and not(stops)
    val sweeping = running and revoked
    val d = verifierSecond(holders.get(DISPATCH), rule, at, dispatchAdvance, dispatchDelay, live, sweeping)
    val l = verifierSecond(holders.get(LISTENER), rule, at, listenerAdvance, listenerDelay, live, sweeping)
    val b = renewerSecond(holders.get(RENEWER), rule, at, renewerAdvance, renewerDelay, live, sweeping)
    val commitNow = live and commits and (d.sent or l.sent or b.sent)
    all {
      advances(now, holders.get(DISPATCH).clock).contains(dispatchAdvance),
      advances(now, holders.get(LISTENER).clock).contains(listenerAdvance),
      advances(now, holders.get(RENEWER).clock).contains(renewerAdvance),
      FLIGHTS.contains(dispatchDelay),
      FLIGHTS.contains(listenerDelay),
      FLIGHTS.contains(renewerDelay),
      now' = at,
      holders' = Map(DISPATCH -> d, LISTENER -> l, RENEWER -> b),
      airlockAccepted' = grantLive,
      grantLive' = (grantLive and not(commitNow)),
      revokedAt' = if (commitNow) at else revokedAt,
      reconcilerRunning' = running,
      rule' = rule,
    }
  }

  action randomStep = {
    nondet dispatchAdvance = advances(now, holders.get(DISPATCH).clock).oneOf()
    nondet listenerAdvance = advances(now, holders.get(LISTENER).clock).oneOf()
    nondet renewerAdvance = advances(now, holders.get(RENEWER).clock).oneOf()
    nondet dispatchDelay = FLIGHTS.oneOf()
    nondet listenerDelay = FLIGHTS.oneOf()
    nondet renewerDelay = FLIGHTS.oneOf()
    nondet commits = Set(true, false).oneOf()
    nondet stops = Set(true, false).oneOf()
    stepWith(dispatchAdvance, listenerAdvance, renewerAdvance,
      dispatchDelay, listenerDelay, renewerDelay, commits, stops)
  }

  action extremeStep = {
    val at = now + 1
    val clock = if (at <= 5) at + 1 else if (at == 6) 6 else at - 1
    stepWith(clock - holders.get(DISPATCH).clock, clock - holders.get(LISTENER).clock,
      clock - holders.get(RENEWER).clock, 4, 4, 4, at == 1, true)
  }

  // afterCommit is whether this second comes after the revocation's commit.
  val afterCommit = revokedAt >= 0 and now > revokedAt
  // tokenLate is whether a holder admitted the revoked token more than BOUND after the commit.
  val tokenLate = afterCommit and now - revokedAt > BOUND and HOLDERS.exists(h => holders.get(h).accepted)
  // grantLate is whether the airlock admitted a request of the revoked grant after the commit.
  // It is false in every state by construction, so the airlock's half of withinBound holds by
  // construction and no simulation can break it: step sets airlockAccepted' to grantLive as the
  // second began and grantLive' to grantLive and not(commitNow), so the commit's own second is not
  // after the commit and every later second reads the grant revoked. The conjunct stays so that
  // withinBound states the whole bound; the evidence that the airlock refuses a revoked grant is
  // the live test, cmd/cipherd's TestARevocationStopsEveryHolderWithinTenSeconds, not this model.
  val grantLate = afterCommit and airlockAccepted
  // withinBound is the independent-holder invariant. It reads no reconciler state.
  val withinBound = not(tokenLate) and not(grantLate)
}

// revocation is the model of the holders as built: each counts from its own send.
module revocation {
  import revocationRules.*

  action init = initWith(FROM_SEND)
  action step = randomStep

  invariant bounded = withinBound
}

// Both extreme-skew modules use the same legal choices with opposite deadline rules.
module sendFromExtremeSkew {
  import revocationRules.*

  action init = initWith(FROM_SEND)
  action step = extremeStep

  invariant bounded = withinBound
}

module countFromAnswer {
  import revocationRules.*

  action init = initWith(FROM_ANSWER)
  action step = extremeStep

  val bounded = withinBound
}
