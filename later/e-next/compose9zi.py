
n9[LB + "host-records-claude-two-terminals.ts"] = open(E+"two-terminals.ts.txt").read()
f = "host-records-agent.ts"
t = one(g(f), "const tmux = `${root}/tmux`;", "const tmux = `${root}/${launch.isBeside ? \"tmux-beside\" : \"tmux\"}`;")
t = one(t, "const raw = `${root}/host-output.log`;", "const raw = `${root}/${launch.isBeside ? \"host-output-beside.log\" : \"host-output.log\"}`;")
n9[LB + f] = t
f = "host-records-host.ts"
t = one(g(f), """  localKeeper = false;
""", """  localKeeper = false;
  /** Another terminal of this conversation runs on the same root. */
  isBeside = false;
""")
t = one(t, """      forkFrom: this.forkFrom,
""", """      forkFrom: this.forkFrom,
      isBeside: this.isBeside,
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "handled", name: "refused-in-an-idle-session", placement: ["local"] },
""", """  { case: "handled", name: "refused-in-an-idle-session", placement: ["local"] },
  { case: "handled", name: "two-terminals-one-command", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "refused-in-an-idle-session": claudeRefusedInAnIdleSession,
""", """      "refused-in-an-idle-session": claudeRefusedInAnIdleSession,
      "two-terminals-one-command": claudeTwoTerminals,
""")
t = one(t, 'import { unsubscribedByAPerson } from "./host-records-unsubscribe";', 'import { unsubscribedByAPerson } from "./host-records-unsubscribe";\nimport { claudeTwoTerminals } from "./host-records-claude-two-terminals";')
n9[LB + f] = t
