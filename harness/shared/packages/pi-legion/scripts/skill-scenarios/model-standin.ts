#!/usr/bin/env bun
import { appendFileSync, existsSync, readFileSync } from "node:fs";
import path from "node:path";
import {
  type Block,
  type Cleanup,
  call,
  messageStream,
  serveStandin,
  toolResultsIn,
} from "@legion/pi-shared/test/omp-harness";
import { z } from "zod";

export const MODEL_STANDIN_MESSAGE =
  "This is the model stand-in of the skill-scenario rig: it answers every turn with this one message and calls no tool.";
export const STANDIN_SCRIPT = "standin-script.json";
export const StandinScript = z.strictObject({
  calls: z
    .array(z.strictObject({ tool: z.string().min(1), input: z.record(z.string(), z.unknown()) }))
    .length(2),
});
const SCRIPT_WAIT_MS = 30_000;
const MESSAGES = "/anthropic/v1/messages";
const OWN_CALL = "toolu_msg_standin_";

async function readScript(file: string): Promise<z.infer<typeof StandinScript> | string> {
  const deadline = Date.now() + SCRIPT_WAIT_MS;
  let why = `${file} was never written`;
  while (Date.now() < deadline) {
    if (existsSync(file)) {
      try {
        return StandinScript.parse(JSON.parse(readFileSync(file, "utf8")));
      } catch (error) {
        why = `${file} is no script: ${error instanceof Error ? error.message : String(error)}`;
      }
    }
    await Bun.sleep(100);
  }
  return why;
}

if (import.meta.main) {
  const [log, ...rest] = Bun.argv.slice(2);
  if (log === undefined || rest.length > 0) {
    console.error("usage: bun model-standin.ts <log file>");
    process.exit(2);
  }
  const report = process.env.SKILL_SCENARIOS_MODEL === "standin-report";
  const scriptFile = path.join(path.dirname(log), STANDIN_SCRIPT);
  const cleanup: Cleanup = [];
  let turns = 0;
  const { base } = serveStandin(
    cleanup,
    async (url, body, request) => {
      const messages = request.method === "POST" && url.pathname === MESSAGES;
      if (messages) turns += 1;
      const turn = turns;
      const line: Record<string, unknown> = {
        at: new Date().toISOString(),
        method: request.method,
        path: url.pathname,
        answered: messages ? turn : null,
      };
      let blocks: Block[] = [{ type: "text", text: MODEL_STANDIN_MESSAGE }];
      let failure: string | undefined;
      if (messages && report) {
        const results = toolResultsIn({ path: url.pathname, body }).filter((result) =>
          result.tool_use_id.startsWith(OWN_CALL)
        );
        line.toolResult = results.at(-1)?.text ?? null;
        const script = await readScript(scriptFile);
        if (typeof script === "string") failure = script;
        else {
          const next = script.calls[results.length];
          if (next !== undefined) blocks = [call(next.tool, next.input)];
        }
      } else if (report) line.toolResult = null;
      appendFileSync(log, `${JSON.stringify(line)}\n`);
      if (failure !== undefined) return Response.json({ error: failure }, { status: 500 });
      if (messages) {
        return new Response(messageStream(blocks, `msg_standin_${turn}`), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    },
    report ? { idleTimeout: Math.ceil(SCRIPT_WAIT_MS / 1000) + 5 } : undefined
  );
  const stop = async () => {
    for (const step of cleanup.reverse()) await step();
    process.exit(0);
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  console.log(`listening on ${base}`);
}
