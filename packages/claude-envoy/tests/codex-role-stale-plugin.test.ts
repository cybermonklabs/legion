import { test } from "bun:test"
import stalePluginRefusals from "../../contracts/fixtures/daemon-api/stale-plugin-refusals.json"
import { codexOutcomeFixture } from "./codex-role-outcome-fixture"

const { checkQueuedOutcome } = codexOutcomeFixture()
const stalePluginText = stalePluginRefusals.stale.error

for (const { name, ...refusal } of [
  {
    name: "a stale plugin",
    status: 409,
    body: stalePluginRefusals.stale,
    keepsLifecycle: true,
  },
  {
    name: "a missing plugin contract",
    status: 409,
    body: stalePluginRefusals.unrecorded,
    keepsLifecycle: true,
  },
  { name: "a malformed refusal", status: 409, body: { message: stalePluginText } },
  {
    name: "another conflict",
    status: 409,
    body: { error: `another conflict: ${stalePluginText}` },
  },
  { name: "stale plugin text with HTTP 403", status: 403, body: stalePluginRefusals.stale },
  {
    name: "stale plugin text with a refusal code",
    status: 409,
    body: { ...stalePluginRefusals.stale, code: "STALE_PLUGIN_CONTRACT" },
  },
  {
    name: "stale plugin text with a trailing newline",
    status: 409,
    body: { error: `${stalePluginText}\n` },
  },
] as const) {
  const action = "keepsLifecycle" in refusal ? "continues" : "stops"
  test(`Codex queued outcome ${action} on ${name}`, () => checkQueuedOutcome(refusal))
}
