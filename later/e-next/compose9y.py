
f = "host-records-claude-early-end.ts"
n9[LB + f] = one(g(f), """export const claudeEndedInTheCompaction = endsEarly("compaction", ["types-on", "dies"], 1);
""", """export const claudeEndedInTheCompaction = endsEarly("compaction", ["types-on", "dies"], 1);

export const claudeClearedInTheCompaction = endsEarly("compaction", ["clears"], 1);
""")
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "handled", name: "ended-in-a-compaction", placement: ["local"] },
""", """  { case: "handled", name: "ended-in-a-compaction", placement: ["local"] },
  { case: "handled", name: "cleared-in-a-compaction", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "ended-in-a-compaction": claudeEndedInTheCompaction,
""", """      "ended-in-a-compaction": claudeEndedInTheCompaction,
      "cleared-in-a-compaction": claudeClearedInTheCompaction,
""")
n9[LB + f] = one(t, """  claudeEndedInTheCompaction,
""", """  claudeClearedInTheCompaction,
  claudeEndedInTheCompaction,
""")
