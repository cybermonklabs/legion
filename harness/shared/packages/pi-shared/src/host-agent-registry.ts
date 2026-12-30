// Static import would fail plugin loading on hosts without this optional registry module.
export const hostAgentRegistry = await import(
  "@oh-my-pi/pi-coding-agent/registry/agent-registry"
).then(
  (module) => module.AgentRegistry,
  () => undefined
);
