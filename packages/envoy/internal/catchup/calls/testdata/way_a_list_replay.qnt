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

  // A difference between model and code: the model rests a change on the renewal's own number, and the service on the
  // number of the list's first writing. So no change of a session comes after a renewal of its list.
  def firstWritten(s: str): bool = ent(standing(s)).fw == standing(s)

  // A difference between model and code: the model lets a session without the right to P take on P's topic after the
  // closing, and the service refuses that topic.
  def mayFollow(s: str, ts: Set[str]): bool =
    not(closed) or ses.get(s).sees.contains("P") or ent(standing(s)).topics.contains("A") or not(ts.contains("A"))

  def firstEntryIsYoung: bool = env.now < env.stored.get(ent(log.first).uid) / SUB + MAXAGE
}

module wayAListReplay {
  import wayA.* from "../../../../../../tests/models/way-a/way_a"
  import wayAListSteps.*

  action init: bool = initProfile("logCut")

  // s1 loses P before its list is renewed, since no change comes after a renewal.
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
