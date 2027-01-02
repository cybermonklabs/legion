import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { z } from "zod";
import { browserLegionSettings, legionHarnessBinary } from "./legion-harness-start";

const run = promisify(execFile);
const namespace = "dev.theorem.legion";

export async function harnessWriter(person: string, fact: string) {
  const candidate = legionHarnessBinary(process.env);
  if (!candidate) throw new Error("the local harness binary is required");
  const executable = candidate;
  const settings = browserLegionSettings();
  const meta = { [`${namespace}/actingFor`]: `person:${person}` };
  async function acp(method: string, params: object): Promise<unknown> {
    const { stdout } = await run(executable, [
      "client", "--legion", "--connect", new URL(settings.DISPATCH_HARNESS_URL).host,
      "--token-file", settings.DISPATCH_HARNESS_TOKEN_FILE, `${method} ${JSON.stringify(params)}`,
    ], { timeout: 15_000 });
    for (const line of stdout.trim().split("\n")) {
      const reply = z.object({ result: z.unknown().optional(), error: z.unknown().optional() }).parse(JSON.parse(line));
      if (reply.error !== undefined) throw new Error(`${method}: ${JSON.stringify(reply.error)}`);
      if (reply.result !== undefined) return reply.result;
    }
    throw new Error(`${method} returned no result`);
  }
  const created = await acp("session/new", { cwd: "/", mcpServers: [], _meta: {
    ...meta,
    [`${namespace}/workspace`]: null,
    [`${namespace}/agentDefinition`]: {
      name: "dispatch-btw-writer",
      body: "---\nname: dispatch-btw-writer\nmodel: fixture/dispatch-rig\ntools: []\n---\nAnswer from the record.\n",
    },
  } });
  const { sessionId } = z.object({ sessionId: z.string().uuid() }).parse(created);
  const prompted = await acp("session/prompt", { sessionId, prompt: [{ type: "text", text: fact }], _meta: meta });
  z.object({ stopReason: z.literal("end_turn") }).parse(prompted);
  return {
    sessionId,
    async head() {
      const state = await acp(`_${namespace}/state`, { sessionId, _meta: meta });
      return z.object({ headSeq: z.number().positive() }).parse(state).headSeq;
    },
  };
}
