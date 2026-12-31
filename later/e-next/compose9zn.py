
n9[LB + "host-records-pi-unsubscribe.ts"] = open(E + "pi-unsubscribe.ts.txt").read()
f = "host-records-pi-schedules.ts"
t = one(g(f), """  { case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },
""", """  { case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },
  {
    case: "follows",
    name: "unsubscribed-then-forked",
    placement: ["local"],
    run: piUnsubscribedThenForked,
  },
  {
    case: "upgrade",
    name: "unsubscribed-then-older",
    placement: ["local"],
    base: true,
    run: piUnsubscribedThenOlder,
  },
""")
t = one(t, """import { commandCut, legacyTakeover, newOldNew, returned } from "./host-records-pi-upgrade";
""", """import { piUnsubscribedThenForked, piUnsubscribedThenOlder } from "./host-records-pi-unsubscribe";
import { commandCut, legacyTakeover, newOldNew, returned } from "./host-records-pi-upgrade";
""")
n9[LB + f] = t
