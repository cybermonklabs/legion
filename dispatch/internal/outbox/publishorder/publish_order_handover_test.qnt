/// The constants of publish_order_handover: p1 runs the earlier build. A commit would record the session for the first
/// event, and a lookup does not find it.
module publish_order_handover_test {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 1, SECOND = Set(1, 2), MIN_BATCH = 2, EARLIER = Set("p1"), LOOKUP = Set(2), DESTS = Set("topic", "session")).* from "./publish_order"

  action stay = all { same_process, same_rest }
  action replicates = if (safe < log.length()) replicate else stay
  action arrivesAt(p: str, d: str): bool = if (canArrive(process.get(p).out.get(d))) arrive(p, d) else stay

  // p1 stops before the stream commits the first copy of its batch, and that copy is lost with the leader. p2 sends
  // everything.
  run stopAndLostLeaderTest = init.then(commit).then(commit).then(read("p1")).then(arrive("p1", TOPIC))
    .then(shutDown("p1", Set()))
    .expect(late.map(f => f.events) == Set(Set(2)) and rows.marked == Set() and rows.later == Set())
    .then(ask("p2")).then(readHighest("p2")).then(loseLeader)
    .expect(late == Set())
    .then(read("p2")).then(arrive("p2", TOPIC)).then(replicate).then(hear("p2", TOPIC))
    .then(arrive("p2", TOPIC)).then(arrive("p2", SESSION)).then(replicate)
    .then(hear("p2", TOPIC)).then(hear("p2", SESSION)).then(record("p2"))
    .expect(published and strictOrder and nothingLost)

  // p1 sends the second event's session copy and is killed before its record, so p2 sends both events again. If p2 also
  // sent the first event to the session, that copy would come after p1's of the second.
  run aHandoverKeepsTheSessionsOrderTest = init.then(commit).then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC))
    .then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(replicate)
    .then(kill("p1")).then(expire).then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrivesAt("p2", SESSION)).then(replicates)
    .expect(strictOrder)
    .expect(log == [{ event: 1, to: TOPIC }, { event: 2, to: TOPIC }, { event: 2, to: SESSION }])
}
