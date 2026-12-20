/**
 * CI's LEGION_TEST_NATS_URL names a core-only NATS shared by the pane tests. The rig's listener
 * needs JetStream, so that server must leave the rig on its isolated-container path.
 */
export function controllerP0Services(
  postgres: string | undefined,
  nats: string | undefined,
  jetStream: boolean
): {
  SKILL_SCENARIOS_POSTGRES_URL: string | undefined;
  SKILL_SCENARIOS_NATS_URL: string | undefined;
} {
  const given = jetStream && Boolean(postgres && nats);
  return {
    SKILL_SCENARIOS_POSTGRES_URL: given ? postgres : undefined,
    SKILL_SCENARIOS_NATS_URL: given ? nats : undefined,
  };
}
