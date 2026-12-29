import { beforeAll, describe, expect, test } from "bun:test"
import { existsSync, lstatSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { pluginSkills } from "../../../scripts/plugin-skills"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import { buildCodexPlugin, CODEX_EXPLICIT_SKILLS, codexSkill, parseMode } from "../scripts/build"

const packageRoot = resolve(import.meta.dir, "..")

describe("codexSkill", () => {
  const body = "\n# Title\n\nText.\n"
  const skill = (fields: string): string => `---\nname: x\ndescription: d\n${fields}---${body}`

  test("leaves a skill that sets no invocation field as it is", () => {
    const source = skill("")
    expect(codexSkill("x", source)).toEqual({ skill: source, openaiYaml: null })
  })

  test("drops `disable-model-invocation: false` and writes no openai.yaml", () => {
    expect(codexSkill("x", skill("disable-model-invocation: false\n"))).toEqual({
      skill: skill(""),
      openaiYaml: null,
    })
  })

  // If this test fails because it is brittle, delete it.
  test("turns `disable-model-invocation: true` into Codex's explicit-only policy", () => {
    const name = "thermonuclear-deep-review"
    const shown = CODEX_EXPLICIT_SKILLS[name]
    const result = codexSkill(name, skill("disable-model-invocation: true\n"))
    expect(result.skill).toBe(skill(""))
    expect(result.openaiYaml).toBe(
      [
        "interface:",
        `  display_name: ${JSON.stringify(shown?.displayName)}`,
        `  short_description: ${JSON.stringify(shown?.shortDescription)}`,
        "policy:",
        "  allow_implicit_invocation: false",
        "",
      ].join("\n"),
    )
  })

  test("refuses an explicit-only skill CODEX_EXPLICIT_SKILLS does not describe", () => {
    expect(() => codexSkill("new-skill", skill("disable-model-invocation: true\n"))).toThrow(
      /CODEX_EXPLICIT_SKILLS must describe it/,
    )
  })

  test("refuses a value other than true or false", () => {
    expect(() => codexSkill("x", skill("disable-model-invocation: yes\n"))).toThrow(
      /not true or false/,
    )
  })

  // If this test fails because it is brittle, delete it.
  test("describes each explicit-only skill in Codex's 25 to 64 characters", () => {
    for (const shown of Object.values(CODEX_EXPLICIT_SKILLS)) {
      expect(shown.displayName.trim()).not.toBe("")
      expect(shown.shortDescription.length).toBeGreaterThanOrEqual(25)
      expect(shown.shortDescription.length).toBeLessThanOrEqual(64)
    }
  })
})

describe("parseMode", () => {
  // If this test fails because it is brittle, delete it.
  test("reads each mode and refuses anything else", () => {
    expect(parseMode(["--out", "a"])).toEqual({ kind: "out", dir: "a" })
    expect(parseMode(["--out", "a", "--reads", "r"])).toEqual({ kind: "out", dir: "a", reads: "r" })
    expect(parseMode(["--codex-out", "a"])).toEqual({ kind: "codex-out", dir: "a" })
    expect(parseMode(["--codex-out", "a", "--dist", "d"])).toEqual({
      kind: "codex-out",
      dir: "a",
      dist: "d",
    })
    for (const args of [
      [],
      ["--out"],
      ["--out", "--codex-out"],
      ["--out", "a", "--dist", "d"],
      ["--out", "a", "--reads"],
      ["--out", "a", "--reads", "--dist"],
      ["--codex-out", "a", "--reads", "r"],
      ["--codex-out", "a", "--dist"],
      ["--codex-out", "a", "--other", "d"],
      ["--codex-out", "a", "--dist", "d", "e"],
    ]) {
      expect(parseMode(args)).toBeNull()
    }
  })
})

describe("the built Codex plugin", () => {
  const root = temporaryDirectory("codex-plugin")
  const out = join(root, "codex-envoy")
  const modeChecked = ["package.json", join("bin", "dispatch")]
  const sourceState = (name: string) => {
    const file = join(packageRoot, "codex", name)
    const { mode, ino, ctimeMs, mtimeMs } = lstatSync(file)
    return { mode, ino, ctimeMs, mtimeMs, bytes: readFileSync(file) }
  }
  // biome-ignore lint/suspicious/noExplicitAny: the manifest is read as JSON, as Codex reads it.
  let manifest: any

  beforeAll(async () => {
    const dist = join(root, "dist-in")
    mkdirSync(dist, { recursive: true })
    writeFileSync(join(dist, "envoy-channel.js"), "// a stand-in bundle\n")
    const before = modeChecked.map(sourceState)
    const umask = process.umask(0o002)
    try {
      await buildCodexPlugin(out, dist)
    } finally {
      process.umask(umask)
    }
    expect(modeChecked.map(sourceState)).toEqual(before)
    expect(modeChecked.map((name) => readFileSync(join(out, name)))).toEqual(
      before.map(({ bytes }) => bytes),
    )
    manifest = JSON.parse(readFileSync(join(out, ".codex-plugin", "plugin.json"), "utf8"))
  }, 150_000)

  test("no entry is writable by group or others, though the build ran under umask 0002", () => {
    const entries = [
      out,
      ...readdirSync(out, { recursive: true }).map((entry) => join(out, String(entry))),
    ]
    const writable = entries.filter((path) => {
      const entry = lstatSync(path)
      return !entry.isSymbolicLink() && (entry.mode & 0o022) !== 0
    })
    expect(writable.map((path) => path.slice(out.length))).toEqual([])
    const modes = modeChecked.map((name) => lstatSync(join(out, name)).mode & 0o777)
    expect(modes).toEqual([0o644, 0o755])
  })

  // If this test fails because it is brittle, delete it.
  test("holds the manifests, the hooks, the skills and the given dist/", () => {
    expect(readdirSync(out).sort()).toEqual(
      [".codex-plugin", "README.md", "bin", "dist", "hooks", "package.json", "skills"].sort(),
    )
    expect(readFileSync(join(out, "dist", "envoy-channel.js"), "utf8")).toBe(
      "// a stand-in bundle\n",
    )
    const skills = readdirSync(join(out, "skills")).sort()
    const linked = readdirSync(join(packageRoot, "skills"))
    const fronted = pluginSkills(join(packageRoot, "..", "..", "skills"), "codex-envoy")
    expect(skills).toEqual([...new Set([...linked, ...fronted])].sort())
    expect(skills).toContain("envoy")
    expect(skills).toContain("dispatch-first")
    expect(skills).not.toContain("sdd")
    expect(JSON.parse(readFileSync(join(out, "hooks", "hooks.json"), "utf8"))).toEqual(codexHooks)
  })

  // If this test fails because it is brittle, delete it.
  test("has the manifest shape Codex's validator accepts", () => {
    const allowed = [
      "id",
      "name",
      "version",
      "description",
      "skills",
      "apps",
      "mcpServers",
      "interface",
      "author",
      "homepage",
      "repository",
      "license",
      "keywords",
    ]
    for (const key of Object.keys(manifest)) expect(allowed).toContain(key)
    expect(manifest.name).toMatch(/^[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*$/)
    expect(manifest.version).toMatch(/^\d+\.\d+\.\d+$/)
    expect(manifest.author.name).toBeTruthy()
    expect(manifest.skills).toBe("./skills/")
    for (const field of [
      "displayName",
      "shortDescription",
      "longDescription",
      "developerName",
      "category",
    ]) {
      expect(typeof manifest.interface[field]).toBe("string")
      expect(manifest.interface[field].trim()).not.toBe("")
    }
    expect(manifest.interface.defaultPrompt.length).toBeGreaterThan(0)
    for (const prompt of manifest.interface.defaultPrompt) expect(prompt.trim()).not.toBe("")
  })

  // If this test fails because it is brittle, delete it.
  test("sets no skill to disable-model-invocation, and keeps each explicit-only one out of context", () => {
    for (const name of readdirSync(join(out, "skills"))) {
      const text = readFileSync(join(out, "skills", name, "SKILL.md"), "utf8")
      const frontmatter = /^---\n([\s\S]*?)\n---\n/.exec(text)?.[1] ?? ""
      expect(frontmatter).toMatch(/^name: \S/m)
      expect(frontmatter).toMatch(/^description: \S/m)
      expect(frontmatter).not.toMatch(/disable[-_]model[-_]invocation/)
    }
    for (const name of Object.keys(CODEX_EXPLICIT_SKILLS)) {
      const yaml = readFileSync(join(out, "skills", name, "agents", "openai.yaml"), "utf8")
      expect(yaml).toContain("allow_implicit_invocation: false")
    }
  })

  // If this test fails because it is brittle, delete it.
  test("names the package the Codex marketplace installs", () => {
    const pkg = JSON.parse(readFileSync(join(out, "package.json"), "utf8"))
    expect(pkg.name).toBe("@sjawhar/codex-envoy")
    expect(pkg.version).toBe(manifest.version)
  })

  test("hands the Envoy server SLACK_POST_SECRET_NAME, without which slack_post refuses", () => {
    expect(manifest.mcpServers.envoy.env_vars).toContain("SLACK_POST_SECRET_NAME")
  })
})

describe("the independent codex-envoy package", () => {
  const pluginRoot = resolve(packageRoot, "..", "..", "plugins", "codex-envoy")
  const pluginJson = JSON.parse(
    readFileSync(join(pluginRoot, ".codex-plugin", "plugin.json"), "utf8"),
  )
  const hooksJson = JSON.parse(readFileSync(join(pluginRoot, "hooks", "hooks.json"), "utf8"))
  const pkg = JSON.parse(readFileSync(join(pluginRoot, "package.json"), "utf8"))

  test("the build script produces every dist/ file the manifests reference", () => {
    const distFiles = new Set<string>()

    // MCP server entry
    for (const server of Object.values(pluginJson.mcpServers) as { args: string[] }[]) {
      for (const arg of server.args) {
        if (arg.startsWith("./dist/")) distFiles.add(arg.replace("./", ""))
      }
    }

    // hook commands
    for (const phase of Object.values(hooksJson.hooks) as { hooks: { command: string }[] }[][]) {
      for (const group of phase) {
        for (const hook of group.hooks) {
          const match = hook.command.match(/\$\{PLUGIN_ROOT\}\/(dist\/[^ "]+)/)
          if (match) distFiles.add(match[1] as string)
        }
      }
    }

    // every referenced dist file has an --outfile in the build script
    const buildScript: string = pkg.scripts.build
    for (const dist of distFiles) {
      expect(buildScript).toContain(`--outfile ${dist}`)
    }
  })

  test("the build script names only canonical sources, not local TS shims", () => {
    const buildScript: string = pkg.scripts.build
    // each bun build entry references a real source file that exists
    const entries = [...buildScript.matchAll(/bun build (\S+)/g)].map(([, path]) => path as string)
    expect(entries.length).toBeGreaterThanOrEqual(4)
    for (const entry of entries) {
      expect(existsSync(resolve(pluginRoot, entry))).toBe(true)
    }
    // hooks/ ships the hooks manifest (hooks/hooks.json), not TS sources
    expect(pkg.files).toContain("hooks/**")
  })

  test("hooks sit at hooks/hooks.json, where Codex reads them", () => {
    expect(existsSync(join(pluginRoot, "hooks", "hooks.json"))).toBe(true)
    expect(existsSync(join(pluginRoot, ".codex-plugin", "hooks.json"))).toBe(false)
    expect(pkg.files).toContain("hooks/**")
  })

  test("the env_vars match the canonical codex plugin", () => {
    const canonical = JSON.parse(
      readFileSync(join(packageRoot, "codex", ".codex-plugin", "plugin.json"), "utf8"),
    )
    const canonicalVars = new Set(canonical.mcpServers.envoy.env_vars as string[])
    const independentVars = new Set(pluginJson.mcpServers.envoy.env_vars as string[])
    const missing = [...canonicalVars].filter((v) => !independentVars.has(v))
    const extra = [...independentVars].filter((v) => !canonicalVars.has(v))
    expect(missing).toEqual([])
    expect(extra).toEqual([])
  })

  test("the fronted skill list covers every linked skill name", () => {
    const linked = readdirSync(join(packageRoot, "skills"))
    const fronted = pluginSkills(join(packageRoot, "..", "..", "skills"), "codex-envoy")
    for (const name of linked) {
      expect(fronted).toContain(name)
    }
  })

  test("the prepack applies the codexSkill transform to disable-model-invocation skills", () => {
    // The prepack runs: fronted-pack-skills.sh (stages raw copies) then prepack-skills.ts (transforms)
    expect(pkg.scripts.prepack).toContain("prepack-skills.ts")
    expect(existsSync(resolve(pluginRoot, "scripts", "prepack-skills.ts"))).toBe(true)

    // Verify the transform produces the right output for each actual skill
    const repoSkills = resolve(packageRoot, "..", "..", "skills")
    for (const name of Object.keys(CODEX_EXPLICIT_SKILLS)) {
      const source = readFileSync(join(repoSkills, name, "SKILL.md"), "utf8")
      expect(source).toContain("disable-model-invocation: true")

      const { skill, openaiYaml } = codexSkill(name, source)
      // The transform removes disable-model-invocation from the SKILL.md
      expect(skill).not.toContain("disable-model-invocation")
      // The transform generates an openai.yaml with policy
      expect(openaiYaml).not.toBeNull()
      expect(openaiYaml).toContain("allow_implicit_invocation: false")
      expect(openaiYaml).toContain("interface:")
      expect(openaiYaml).toContain("policy:")
    }
  })

  test("the existing source openai.yaml is replaced by the codexSkill transform, not shipped as-is", () => {
    const repoSkills = resolve(packageRoot, "..", "..", "skills")
    for (const name of Object.keys(CODEX_EXPLICIT_SKILLS)) {
      // The source has a bare top-level allow_implicit_invocation (the Claude format)
      const sourceYaml = readFileSync(join(repoSkills, name, "agents", "openai.yaml"), "utf8")
      expect(sourceYaml.trim()).toBe("allow_implicit_invocation: false")

      // The codexSkill transform produces a richer format with interface + policy
      const source = readFileSync(join(repoSkills, name, "SKILL.md"), "utf8")
      const { openaiYaml } = codexSkill(name, source)
      expect(openaiYaml).not.toBe(sourceYaml.trim())
      expect(openaiYaml).toContain("display_name:")
      expect(openaiYaml).toContain("short_description:")
    }
  })
})

describe("the independent codex-dispatch package", () => {
  const dispatchRoot = resolve(packageRoot, "..", "..", "plugins", "codex-dispatch")
  const dispatchPluginJson = JSON.parse(
    readFileSync(join(dispatchRoot, ".codex-plugin", "plugin.json"), "utf8"),
  )
  const dispatchHooksJson = JSON.parse(
    readFileSync(join(dispatchRoot, "hooks", "hooks.json"), "utf8"),
  )
  const dispatchPkg = JSON.parse(readFileSync(join(dispatchRoot, "package.json"), "utf8"))

  test("the build script produces every dist/ file the manifests reference", () => {
    const distFiles = new Set<string>()

    // MCP server entry
    for (const server of Object.values(dispatchPluginJson.mcpServers) as { args: string[] }[]) {
      for (const arg of server.args) {
        if (arg.startsWith("./dist/")) distFiles.add(arg.replace("./", ""))
      }
    }

    // hook commands
    for (const phase of Object.values(dispatchHooksJson.hooks) as {
      hooks: { command: string }[]
    }[][]) {
      for (const group of phase) {
        for (const hook of group.hooks) {
          const match = hook.command.match(/\$\{PLUGIN_ROOT\}\/(dist\/[^ "]+)/)
          if (match) distFiles.add(match[1] as string)
        }
      }
    }

    // every referenced dist file has a bun build --outfile or build-dispatch-cli.sh in the build script
    const buildScript: string = dispatchPkg.scripts.build
    for (const dist of distFiles) {
      expect(
        buildScript.includes(`--outfile ${dist}`) || buildScript.includes("build-dispatch-cli.sh"),
      ).toBe(true)
    }
  })

  test("the build script names only sources that exist", () => {
    const buildScript: string = dispatchPkg.scripts.build
    const entries = [...buildScript.matchAll(/bun build (\S+)/g)].map(([, path]) => path as string)
    expect(entries.length).toBeGreaterThanOrEqual(3)
    for (const entry of entries) {
      expect(existsSync(resolve(dispatchRoot, entry))).toBe(true)
    }
  })

  test("hooks sit at hooks/hooks.json, where Codex reads them", () => {
    expect(existsSync(join(dispatchRoot, "hooks", "hooks.json"))).toBe(true)
    expect(existsSync(join(dispatchRoot, ".codex-plugin", "hooks.json"))).toBe(false)
    expect(dispatchPkg.files).toContain("hooks/**")
  })

  test("the fronted skill list covers every linked skill name", () => {
    const linked = readdirSync(join(dispatchRoot, "skills")).filter((n) => n !== ".gitkeep")
    const fronted = pluginSkills(join(packageRoot, "..", "..", "skills"), "codex-dispatch")
    for (const name of linked) {
      expect(fronted).toContain(name)
    }
  })
})
