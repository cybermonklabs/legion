
f = "host-records-agent.ts"
t = g(f)
t = one(t, """for (const directory of [
  root,
""", """const memory = "/run/host-records";
const runtimeDirectory = existsSync(memory) ? `${memory}/session` : `${root}/runtime`;
for (const directory of [
  root,
""")
t = one(t, """  `${root}/runtime`,
  `${root}/proof`,
""", """  runtimeDirectory,
  `${root}/proof`,
""")
t = one(t, "  XDG_RUNTIME_DIR: `${root}/runtime`,", "  XDG_RUNTIME_DIR: runtimeDirectory,")
n9[LB + f] = t

f = "host-records-host.ts"
t = g(f)
t = one(t, """              { name: "disk", emptyDir: {} },
""", """              { name: "disk", emptyDir: {} },
              { name: "memory", emptyDir: { medium: "Memory", sizeLimit: "16Mi" } },
""")
t = one(t, """                  { name: "disk", mountPath: "/proof" },
""", """                  { name: "disk", mountPath: "/proof" },
                  { name: "memory", mountPath: "/run/host-records" },
""")
n9[LB + f] = t

f = "host-records-claude-sessions.ts"
t = g(f)
t = one(t, """          await host.stored("records"),
          "",
          "The base image saved a record of this build"
""", """          (await host.stored("records")).trim(),
          "",
          "The base image saved a record of this build"
""")
n9[LB + f] = t
