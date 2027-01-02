/// The constants of publish_order_release: p1 runs the earlier build. A commit would record the session for the first
/// event, and a lookup does not find it.
module publish_order_release_test {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 0, SECOND = Set(1, 2), MIN_BATCH = 2, EARLIER = Set("p1"), LOOKUP = Set(2), DESTS = Set("topic", "session")).* from "./publish_order"

  // p1 publishes the first event to the recipients that its lookup finds, and nothing sends the event again.
  run theEarlierBuildLooksRecipientsUpTest = init.then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(record("p1"))
    .expect(rows.marked == Set(1))
    .expect(nothingLost)

  // The earlier build knows a fast batch and which events went before, so the new one takes over beside it.
  run theNewBuildTakesABatchOverTest = init.then(commit).then(commit).then(read("p1"))
    .expect(process.get("p1").out.get(TOPIC).batch)
    .then(arrive("p1", TOPIC)).then(replicate).then(kill("p1"))
    .then(expire).then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .expect(not(process.get("p2").out.get(TOPIC).batch) and not(process.get("p2").recipients.contains({ event: 1, to: SESSION })))
    .then(arrive("p2", TOPIC)).then(hear("p2", TOPIC))
    .then(arrive("p2", TOPIC)).then(arrive("p2", SESSION)).then(replicate).then(hear("p2", TOPIC)).then(hear("p2", SESSION))
    .then(record("p2"))
    .expect(published and strictOrder and once and nothingLost)
}
