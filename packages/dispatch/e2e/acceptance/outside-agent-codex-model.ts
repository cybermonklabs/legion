import { appendFileSync, readFileSync } from "node:fs";

interface Plan {
  readonly nonce: string;
  readonly issue: string;
  readonly comment: string;
  readonly inbound: string;
  readonly control: string;
  readonly outbound: string;
  readonly outboundTo: string;
  readonly waitCalls: number;
  readonly waitSeconds: number;
}

type Item = Record<string, unknown>;

export interface Tool {
  readonly name: string;
  readonly namespace?: string;
}

export type LogLine = Record<string, string | number | boolean>;

export interface Turn {
  readonly items: readonly Item[];
  readonly log: readonly LogLine[];
}

const text = (value: unknown): string => (typeof value === "string" ? value : "");

export function word(value: string): string {
  return value.replace(/[^ -~]+|["\\]+/g, " ").slice(0, 200);
}

function findTool(tools: unknown, name: string): Tool | undefined {
  if (!Array.isArray(tools)) return undefined;
  for (const tool of tools as Item[]) {
    const own = text(tool.name);
    if (own === `mcp__envoy__${name}`) return { name: own };
    if (Array.isArray(tool.tools) && own.includes("envoy")) {
      for (const inner of tool.tools as Item[]) {
        if (text(inner.name) === name) return { name, namespace: own };
      }
    }
  }
  return undefined;
}

export function runOf(input: readonly Item[]): string {
  for (const item of input) {
    if (item.role !== "user") continue;
    const run = /outside-e2e codex-run ([a-z-]+) /.exec(JSON.stringify(item.content ?? ""));
    if (run !== null) return run[1] as string;
  }
  return "";
}

function outputText(output: unknown): string {
  if (typeof output === "string") return output;
  if (Array.isArray(output)) return output.map((part) => text((part as Item).text)).join("\n");
  return "";
}

function exitOf(output: string): number {
  const exit = /\[exit (\d+)\]\s*$/.exec(output);
  return exit === null ? -1 : Number(exit[1]);
}

function whoamiOf(output: string): LogLine {
  const exit = exitOf(output);
  const named = /may write project (\S+) and no other|Its token names project ([^\s.]+)\./.exec(
    output
  );
  return {
    exit,
    session: word(/Session (\S+) /.exec(output)?.[1] ?? ""),
    owner: word(/ acts for ([^\s:]+):/.exec(output)?.[1] ?? ""),
    project: word(named?.[1] ?? named?.[2] ?? ""),
    elsewhere: word(/Your credential names session (\S+),/.exec(output)?.[1] ?? ""),
    ...(exit === 0 ? {} : { detail: word(output.replace(/\s+/g, " ").trim()) }),
  };
}

export function commentOf(output: string): LogLine {
  const id = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/.exec(output);
  return { exit: exitOf(output), comment_id: id?.[0] ?? "" };
}

export function sentOf(output: string): LogLine {
  const failed = /tool call error|Mcp error|not ready|refused|failed/i.test(output);
  return { ok: !failed, detail: word(output.replace(/\s+/g, " ").trim()) };
}

function message(content: string, n: number): Item {
  return {
    content: [{ annotations: [], text: content, type: "output_text" }],
    id: `msg_${n}`,
    role: "assistant",
    status: "completed",
    type: "message",
  };
}

function call(tool: Tool, step: string, n: number, args: unknown): Item {
  return {
    arguments: JSON.stringify(args),
    call_id: `outside-${step}-${n}`,
    id: `fc_${n}`,
    name: tool.name,
    type: "function_call",
    ...(tool.namespace === undefined ? {} : { namespace: tool.namespace }),
  };
}

function nextTurn(
  plan: Plan,
  body: { readonly tools?: unknown; readonly input?: readonly Item[] },
  n: number,
  logged: Set<string>,
  now: number
): Turn {
  const input = body.input ?? [];
  const run = runOf(input);
  const log: LogLine[] = [];
  const once = (mark: string, line: LogLine): void => {
    if (logged.has(`${run}:${mark}`)) return;
    logged.add(`${run}:${mark}`);
    log.push(line);
  };
  if (run === "") return { items: [message("outside-e2e: no run named", n)], log };

  let dispatch = findTool(body.tools, "dispatch");
  let send = findTool(body.tools, "envoy_send");
  let searched = false;
  for (const item of input) {
    if (item.type !== "tool_search_output") continue;
    searched = true;
    dispatch ??= findTool(item.tools, "dispatch");
    send ??= findTool(item.tools, "envoy_send");
  }
  const listed = Array.isArray(body.tools) ? (body.tools as Item[]) : undefined;
  const offersSearch = listed?.some((tool) => tool.type === "tool_search") ?? false;
  const offersShell = listed?.some((tool) => tool.name === "exec_command") ?? false;
  const offersPlugin = dispatch !== undefined || send !== undefined;
  if (listed !== undefined && !offersSearch && !offersShell && !offersPlugin && !searched)
    return { items: [message(`outside-e2e: not the turn of ${run}`, n)], log };
  if (dispatch === undefined && !searched && offersSearch) {
    return {
      items: [
        {
          arguments: { limit: 20, query: "envoy dispatch send" },
          call_id: `outside-search-${n}`,
          execution: "client",
          id: `ts_${n}`,
          status: "completed",
          type: "tool_search_call",
        },
      ],
      log,
    };
  }
  const named = (tool: Tool | undefined): string =>
    tool === undefined
      ? ""
      : word(`${tool.namespace ?? ""}${tool.namespace ? "." : ""}${tool.name}`);
  once("tools", { step: "tools", dispatch: named(dispatch), send: named(send) });
  if (dispatch === undefined || (run === "main" && send === undefined)) {
    once("end", { step: "end" });
    return { items: [message("outside-e2e: the plugin's tools are not listed", n)], log };
  }

  const outputs = new Map<string, string>();
  for (const item of input) {
    if (item.type === "function_call_output")
      outputs.set(text(item.call_id), outputText(item.output));
  }
  const calls = input.filter(
    (item) => item.type === "function_call" && text(item.call_id).startsWith("outside-")
  );
  const answered = (step: string): string | undefined => {
    for (const each of calls) {
      const id = text(each.call_id);
      if (id.startsWith(`outside-${step}-`) && outputs.has(id)) return outputs.get(id);
    }
    return undefined;
  };
  const whole = JSON.stringify(input);
  if (whole.includes(plan.control)) once("control", { step: "control", at: now });

  const whoami = answered("whoami");
  if (whoami === undefined)
    return { items: [call(dispatch, "whoami", n, { args: ["whoami"] })], log };
  once("whoami", { step: "whoami", ...whoamiOf(whoami) });
  if (run !== "main") {
    once("end", { step: "end" });
    return { items: [message(`outside-e2e ${run} done`, n)], log };
  }

  if (plan.issue !== "") {
    const comment = answered("comment");
    if (comment === undefined) {
      return {
        items: [
          call(dispatch, "comment", n, {
            args: ["comment", "--issue", plan.issue, "--body-file", "-"],
            stdin: plan.comment,
          }),
        ],
        log,
      };
    }
    once("comment", { step: "comment", ...commentOf(comment) });
  }

  const waits = calls.filter((each) => text(each.call_id).startsWith("outside-wait-")).length;
  if (!whole.includes(plan.inbound)) {
    if (waits < plan.waitCalls) {
      const shell: Tool = { name: "exec_command" };
      return { items: [call(shell, "wait", n, { cmd: `sleep ${plan.waitSeconds}` })], log };
    }
    once("wait-ended", { step: "wait-ended", waits });
    once("end", { step: "end" });
    return { items: [message("outside-e2e: no message reached the session", n)], log };
  }
  once("inbound", { step: "inbound", at: now, waits });

  const sent = answered("send");
  if (sent === undefined) {
    once("send", { step: "send", at: now });
    return {
      items: [
        call(send as Tool, "send", n, { message: plan.outbound, session_id: plan.outboundTo }),
      ],
      log,
    };
  }
  once("sent", { step: "sent", ...sentOf(sent) });
  once("end", { step: "end" });
  return { items: [message("outside-e2e main done", n)], log };
}

export function events(id: string, items: readonly Item[]): string {
  const all: Item[] = [{ response: { id }, type: "response.created" }];
  for (const item of items) all.push({ item, type: "response.output_item.done" });
  all.push({
    response: {
      id,
      usage: {
        input_tokens: 1,
        input_tokens_details: { cached_tokens: 0 },
        output_tokens: 1,
        output_tokens_details: { reasoning_tokens: 0 },
        total_tokens: 2,
      },
    },
    type: "response.completed",
  });
  return all.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join("");
}

if (import.meta.main) {
  const [planFile = "", logFile = ""] = Bun.argv.slice(2);
  if (planFile === "" || logFile === "") {
    process.stdout.write(`${JSON.stringify({ unknown: "usage: <plan.json> <log.jsonl>" })}\n`);
    process.exit(2);
  }
  const plan = JSON.parse(readFileSync(planFile, "utf8")) as Plan;
  const logged = new Set<string>();
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "GET" && url.pathname === "/_ready") return new Response(plan.nonce);
      if (request.method !== "POST" || !url.pathname.endsWith("/responses")) {
        return Response.json({ error: { message: `no route ${url.pathname}` } }, { status: 404 });
      }
      requests += 1;
      let body: { tools?: unknown; input?: Item[] } = {};
      try {
        body = (await request.json()) as typeof body;
      } catch {}
      const turn = nextTurn(plan, body, requests, logged, Date.now());
      const run = runOf(body.input ?? []);
      for (const line of turn.log) appendFileSync(logFile, `${JSON.stringify({ run, ...line })}\n`);
      return new Response(events(`resp_${requests}`, turn.items), {
        headers: { "content-type": "text/event-stream" },
      });
    },
  });
  process.stdout.write(`${JSON.stringify({ port: server.port })}\n`);
}
