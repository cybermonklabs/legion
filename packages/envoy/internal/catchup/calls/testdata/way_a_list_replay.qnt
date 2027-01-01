// -*- mode: Bluespec; -*-
// Histories of module wayA for the real call `list` of the read service, without fan-out. wayAListReplay draws them at
// random, and wayAListOrder is a fixed one.
module wayAListSteps {
  import wayA.* from "../../../../../../tests/models/way-a/way_a"

  pure val COUNTS = Map(
    "follow" -> 3, "rights" -> 2, "lose" -> 1, "rewrite" -> 2, "publish" -> 2, "close" -> 1, "ageLog" -> 3, "qstart" -> 1,
  )

  // No profile of module wayA lets a session change its list more than once. So each history starts in profile "logCut",
  // which keeps the stored times, and takes these counts in its first step. "qstart", which no other step here reads, says
  // that the step was taken.
  action allow: bool = all {
    not(allowed("qstart")),
    env' = { ...env, budget: BUDGET_KEYS.mapBy(k => if (COUNTS.keys().contains(k)) COUNTS.get(k) else 0) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }

  def standing(s: str): int = listNum(s, log.last + 1)

  // The model rests a change on the last entry's own number and the service on that of the list's first writing, while
  // each reader asks only whether there is one, so no change of a session comes after a renewal here.
  def firstWritten(s: str): bool = ent(standing(s)).fw == standing(s)

  // The model lets a session follow a topic that is closed to it and withholds each copy, and the service refuses or
  // removes the topic, so no history here takes that step.
  def mayFollow(s: str, ts: Set[str]): bool =
    not(closed) or ses.get(s).sees.contains("P") or ent(standing(s)).topics.contains("A") or not(ts.contains("A"))

  def firstEntryIsYoung: bool = env.now < env.stored.get(ent(log.first).uid) / SUB + MAXAGE
}

module wayAListReplay {
  import wayA.* from "../../../../../../tests/models/way-a/way_a"
  import wayAListSteps.*

  action init: bool = initProfile("logCut")

  // s1 loses P before its list is renewed, since no change comes after a renewal. loseStart is left out: the model finds
  // a lost list at the next heartbeat, and the service only once fan-out's place has reached the list's number.
  action step: bool = any {
    allow,
    all {
      allowed("qstart"),
      any {
        nondet t = TOPICS.oneOf() publish(t),
        nondet s = SESSIONS.oneOf() any {
          nondet ts = TOPICS.powerset().oneOf() all { firstWritten(s), mayFollow(s, ts), follow(s, ts) },
          all { firstWritten(s), rehash(s) },
          all { s != "s1" or not(allowed("lose")), rewrite(s) },
        },
        all { firstWritten("s1"), loseP },
        close,
        ageLog,
        all { allowed("ageLog"), firstEntryIsYoung, tick(MAXAGE) },
      },
    },
  }
}

module wayAListOrder {
  import wayA.* from "../../../../../../tests/models/way-a/way_a"
  import wayAListSteps.*

  action init: bool = initProfile("logCut")

  // s1 takes A off, a message comes, s1 loses P, and takes A on again.
  action step: bool = any {
    allow,
    all {
      allowed("qstart"),
      any {
        all { log.last == 2, follow("s1", Set("B")) },
        all { log.last == 3, publish("B") },
        all { log.last == 4, loseP },
        all { log.last == 5, follow("s1", Set("A", "B")) },
      },
    },
  }
}
