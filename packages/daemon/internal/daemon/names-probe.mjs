export default async function probePromptNames(pi) {
  process.stderr.write("LEGION_LAUNCH_PROBE=loaded\n");
  const roleFiles = process.env.LEGION_PROMPT_ROOTS;
  const roots = roleFiles
    ? {
        explicit: roleFiles.split(":"),
        mode: "explicit-only",
        configured: [],
        configuredLevel: "user",
      }
    : undefined;
  const cwd = process.cwd();
  const agents = await resolve("LEGION_PROMPT_AGENTS", async () => {
    const { discoverAgents } = await import("@oh-my-pi/pi-coding-agent/task/discovery");
    return (await discoverAgents(cwd, undefined, roots)).agents;
  });
  if (agents && !process.env.LEGION_SKIP_AGENT_MODELS) {
    pi.on("session_shutdown", (_event, ctx) => agentModels(agents, ctx));
  }
  await resolve("LEGION_PROMPT_SKILLS", async () => {
    const { loadSkills } = await import("@oh-my-pi/pi-coding-agent/extensibility/skills");
    const { cfgDisabledExtensions, cfgSkills } = await import(
      "@oh-my-pi/pi-coding-agent/extensibility/settings"
    );
    const { settings } = await import("@oh-my-pi/pi-coding-agent/config/settings");
    const options = {
      ...cfgSkills.get(settings),
      cwd,
      disabledExtensions: cfgDisabledExtensions.get(settings),
      extensionRoots: roots,
    };
    return (await loadSkills(options)).skills;
  });
}

async function resolve(variable, discover) {
  const wanted = (process.env[variable] ?? "").split(",").filter(Boolean);
  if (wanted.length === 0) return undefined;
  try {
    const discovered = await discover();
    const found = new Set(discovered.map((entry) => entry.name));
    const missing = wanted.filter((name) => !found.has(name));
    process.stderr.write(
      missing.length === 0 ? `${variable}=resolved\n` : `${variable}_MISSING=${missing.join(",")}\n`
    );
    return discovered.filter((entry) => wanted.includes(entry.name));
  } catch (error) {
    process.stderr.write(`${variable}_UNRESOLVABLE=${firstLine(error)}\n`);
    return undefined;
  }
}

async function agentModels(agents, ctx) {
  try {
    const keys = await import("@oh-my-pi/pi-coding-agent/config/resolve-config-value");
    keys.setCommandConfigValuesEnabled?.(true);
    const resolver = await import("@oh-my-pi/pi-coding-agent/config/model-resolver");
    const { isAuthenticated, kNoAuth } = await import(
      "@oh-my-pi/pi-coding-agent/config/model-registry"
    );
    const { settings } = await import("@oh-my-pi/pi-coding-agent/config/settings");
    const { cfgTaskAgentModelOverrides } = await import("@oh-my-pi/pi-coding-agent/task/settings");
    const overrides = cfgTaskAgentModelOverrides.get(settings);
    const parent = settings.getModelRole("default");

    const problem = async (declared) => {
      const patterns = resolver.resolveConfiguredModelPatterns(declared, settings);
      const result =
        patterns.length === 0
          ? {}
          : await resolver.resolveModelOverrideWithAuthFallback(
              patterns,
              parent,
              ctx.modelRegistry,
              settings
            );
      if (!result.model) {
        const left = patterns.length > 0 ? patterns : declared;
        const roles = left.filter((pattern) => pattern.startsWith("@"));
        if (roles.length === left.length) {
          return `role ${roles.map((role) => role.slice(1).split(":")[0]).join(",")} is not configured`;
        }
        return `no available model matches ${left.join(",")}`;
      }
      const model = `${result.model.provider}/${result.model.id}`;
      if (result.authFallbackUsed) {
        return `${patterns.join(",")} has no working credentials, so Oh My Pi runs it on the parent's model ${model}`;
      }
      const key = await ctx.modelRegistry.getApiKey(result.model);
      if (key !== kNoAuth && !isAuthenticated(key))
        return `its model ${model} has no working credentials`;
      return undefined;
    };

    const unresolved = [];
    for (const agent of agents) {
      const override = overrides[agent.name];
      const declared = resolver.normalizeModelPatternList(
        resolver.resolveConfiguredModelPatterns(override, settings).length > 0
          ? override
          : agent.model
      );
      if (declared.length === 0) continue;
      const why = await problem(declared);
      if (why) unresolved.push({ agent: agent.name, model: declared.join(","), why });
    }
    process.stderr.write(
      unresolved.length === 0
        ? "LEGION_AGENT_MODELS=resolved\n"
        : unresolved
            .map((entry) => `LEGION_AGENT_MODEL_UNRESOLVED=${JSON.stringify(entry)}\n`)
            .join("")
    );
  } catch (error) {
    process.stderr.write(`LEGION_AGENT_MODELS_UNRESOLVABLE=${firstLine(error)}\n`);
  }
}

function firstLine(error) {
  return String(error?.message ?? error).split("\n")[0];
}
