import { appendFileSync, mkdirSync, readdirSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname, isAbsolute, join, resolve } from "node:path";
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  parseAgentStreamApprovalDecision,
  parseAgentStreamInterrupt,
} from "@legion/contracts";
import {
  CODEX_CATALOG,
  CODEX_MESSAGE_FEATURE,
  CODEX_QUESTION,
  CODEX_REFUSAL,
  CODEX_RESUMED_THREAD_FILE,
  CODEX_SQLITE_HOME,
  CODEX_THREAD_ID,
  type CodexObject,
  type CodexRpc,
  codexConfigurationAdmitted,
  codexControlOwner,
  codexObject,
  codexResumeEndedFile,
  codexStandbyIdentity,
  setCodexThreadAdmission,
} from "../codex-dispatch";
import { codexApprovals } from "./codex-approvals";

const RELOADS = ["thread/start", "thread/resume", "thread/fork"];
const RPC_TIMEOUT_MS = 15_000;

export function safeThreadConfig(params: CodexObject): CodexObject {
  const config = codexObject(params.config);
  if (config === undefined) return params;
  const protectedKeys = [CODEX_QUESTION, CODEX_MESSAGE_FEATURE, CODEX_CATALOG, CODEX_SQLITE_HOME];
  const clean = (entry: CodexObject, path: string): CodexObject => {
    const result: CodexObject = {};
    for (const [key, value] of Object.entries(entry)) {
      const name = path + key;
      if (protectedKeys.some((target) => name === target || name.startsWith(`${target}.`)))
        continue;
      if (protectedKeys.some((target) => target.startsWith(`${name}.`))) {
        const nested = codexObject(value);
        if (nested !== undefined) {
          const cleanNested = clean(nested, `${name}.`);
          if (Object.keys(cleanNested).length !== 0) {
            Object.defineProperty(result, key, { value: cleanNested, enumerable: true });
          }
        }
      } else Object.defineProperty(result, key, { value, enumerable: true });
    }
    return result;
  };
  return { ...params, config: clean(config, "") };
}

interface PendingRequest {
  readonly resolve: (packet: CodexObject) => void;
  readonly reject: (error: Error) => void;
  readonly timeout: ReturnType<typeof setTimeout>;
}

interface HeldMessage {
  readonly text: string;
  readonly messageId: string;
  readonly afterStop: string | undefined;
  readonly finish: (response: Response) => void;
  submission?: string;
  reported: boolean;
}

interface LoadedThread {
  readonly cwd: string;
  readonly admitted: boolean;
  readonly foreground: Map<string, string>;
  stoppedTurn?: string;
  status: string;
  attached: boolean;
}

interface CodexRelayOptions {
  readonly backend: string;
  readonly appServer: () => number | undefined;
  readonly pluginData: string;
  readonly directory: string;
  readonly catalog: string;
  readonly marker: string;
  readonly cwd: string;
  readonly resumeThread?: string | undefined;
}

export async function codexRelay(options: CodexRelayOptions) {
  const backend = new WebSocket(`ws+unix://${options.backend}:/`);
  const opened = Promise.withResolvers<void>();
  const closed = Promise.withResolvers<void>();
  const dead = new Error("the Codex app server disconnected");
  const pending = new Map<number, PendingRequest>();
  const threads = new Map<string, LoadedThread>();
  const refused = new Set<string>();
  const reloading = new Set<string>();
  const messages = new Map<string, HeldMessage[]>();
  const inboxes = new Map<string, string>();
  const standbys = new Map<number, string>();
  const flushing = new Map<string, Promise<void>>();
  const resumedRecord = join(options.directory, CODEX_RESUMED_THREAD_FILE);
  let mayPublishResume = true;
  let terminal: Bun.ServerWebSocket<undefined> | undefined;
  let initialising: Promise<CodexObject> | undefined;
  let next = 0;
  let stopped = false;

  const interrupts = new Map<string, {
    turn: string;
    answer: Promise<number>;
    finish: (status: number) => void;
  }>();

  const approvals = codexApprovals(
    (raw) => backend.send(raw),
    (sessionId, approval, stdinDenial) => {
      try {
        appendFileSync(
          join(options.directory, `${sessionId}.approvals.jsonl`),
          `${JSON.stringify({ sessionId, approval, stdinDenial })}\n`,
          { mode: 0o600 }
        );
      } catch (error) {
        console.error(`dispatch codex: could not record a native approval: ${String(error)}`);
      }
    }
  );
  const acceptsApprovals = (id: string): boolean =>
    threads.get(id)?.attached === true && threads.get(id)?.admitted === true &&
    !reloading.has(id) && !refused.has(id) && !stopped;

  const request = (method: string, params?: CodexObject): Promise<CodexObject> => {
    if (stopped) return Promise.reject(dead);
    const id = ++next;
    const { promise, resolve, reject } = Promise.withResolvers<CodexObject>();
    const timeout = setTimeout(() => {
      pending.delete(id);
      reject(new Error(`Codex ${method} timed out`));
    }, RPC_TIMEOUT_MS);
    pending.set(id, { resolve, reject, timeout });
    try {
      backend.send(JSON.stringify({ id, method, params }));
    } catch (error) {
      pending.delete(id);
      clearTimeout(timeout);
      throw error;
    }
    return promise;
  };
  const call: CodexRpc = async (method, params) => {
    const packet = await request(method, params);
    if (packet.error !== undefined)
      throw new Error(String(codexObject(packet.error)?.message ?? method));
    return codexObject(packet.result) ?? {};
  };

  const settleCommands = async (
    threadId: string,
    commands: ReadonlyMap<string, string>,
    current: () => boolean
  ): Promise<number> => {
    if (commands.size === 0) return 204;
    const running = async () => {
      const remaining = new Set<string>();
      const cursors = new Set<string>();
      let cursor: string | undefined;
      do {
        if (!current()) throw dead;
        const page = await call("thread/backgroundTerminals/list", { threadId, cursor });
        if (!Array.isArray(page.data)) throw new Error("Codex did not list terminals");
        for (const row of page.data) {
          const terminal = codexObject(row);
          if (typeof terminal?.processId !== "string") throw new Error("Missing terminal ID");
          if (!commands.has(terminal.processId)) continue;
          if (commands.get(terminal.processId) !== terminal.itemId)
            throw new Error("Codex terminal changed owners");
          remaining.add(terminal.processId);
        }
        if (page.nextCursor == null) break;
        if (typeof page.nextCursor !== "string" || cursors.has(page.nextCursor))
          throw new Error("Invalid Codex terminal cursor");
        cursor = page.nextCursor;
        cursors.add(cursor);
      } while (cursor);
      return remaining;
    };
    const active = await running();
    for (const processId of active) {
      if (!current()) return 503;
      const result = await call("thread/backgroundTerminals/terminate", { threadId, processId });
      if (typeof result.terminated !== "boolean") return 503;
    }
    return active.size === 0 || (await running()).size === 0 ? 204 : 503;
  };

  const deny = (thread: string): void => {
    refused.add(thread);
    setCodexThreadAdmission(options.directory, thread, false);
    const inbox = inboxes.get(thread);
    if (inbox !== undefined) {
      try {
        const held = join(inbox, "held");
        mkdirSync(held, { mode: 0o700, recursive: true });
        for (const name of readdirSync(join(inbox, "waiting"))) {
          if (!/^\d{15}-[a-f0-9]{8}\.json$/.test(name)) continue;
          try {
            renameSync(join(inbox, "waiting", name), join(held, name));
          } catch {}
        }
      } catch {}
    }
    for (const entry of messages.get(thread) ?? []) {
      if (!entry.reported) entry.finish(new Response(CODEX_REFUSAL, { status: 409 }));
      entry.reported = true;
    }
  };

  const flush = (id: string, reconcile = false): void => {
    if (flushing.has(id) || reloading.has(id) || refused.has(id) || stopped) return;
    const thread = threads.get(id);
    const entries = messages.get(id);
    if (thread?.admitted !== true || thread.status !== "idle" || !entries?.length) return;
    const task = (async () => {
      let entry = entries[0];
      if (entry?.submission !== undefined && reconcile) {
        let cursor: string | undefined;
        const submission = entry.submission;
        do {
          const listed = await call("thread/queue/list", { threadId: id, cursor });
          if (!Array.isArray(listed.data)) throw new Error("Codex returned no queue list");
          if (listed.data.some((row) => codexObject(row)?.id === submission)) return;
          cursor = typeof listed.nextCursor === "string" ? listed.nextCursor : undefined;
        } while (cursor !== undefined);
        if (entries[0] === entry) entries.shift();
        entry = entries[0];
      }
      if (
        entry === undefined ||
        entry.submission !== undefined ||
        reloading.has(id) ||
        refused.has(id) ||
        stopped ||
        thread.status !== "idle"
      )
        return;
      try {
        const result = await call("thread/queue/add", {
          threadId: id,
          input: [{ type: "text", text: entry.text, text_elements: [] }],
          clientUserMessageId: entry.messageId,
        });
        const submission = codexObject(result.queuedSubmission)?.id;
        if (typeof submission !== "string")
          throw new Error("Codex returned no queue submission ID");
        entry.submission = submission;
        if (!entry.reported) entry.finish(new Response(null, { status: 204 }));
        entry.reported = true;
      } catch (error) {
        const index = entries.indexOf(entry);
        if (index >= 0) entries.splice(index, 1);
        if (!entry.reported) entry.finish(new Response(String(error), { status: 503 }));
        return;
      }
      // Codex pauses its queue on interrupt. Only a fresh Send after a
      // confirmed Stop can start its own submission from that paused queue.
      const canStart = () => entry.afterStop !== undefined && entry.afterStop === thread.stoppedTurn &&
        threads.get(id) === thread && acceptsApprovals(id) && thread.status === "idle" &&
        entries[0] === entry;
      if (canStart()) {
        const listed = await call("thread/queue/list", { threadId: id });
        const only = Array.isArray(listed.data) && listed.data.length === 1
          ? codexObject(listed.data[0]) : undefined;
        if (canStart() && listed.nextCursor === null && only?.id === entry.submission &&
            only?.clientUserMessageId === entry.messageId) {
          await call("thread/queue/start", { threadId: id, queuedSubmissionId: entry.submission });
        }
      }
    })()
      .catch(() => undefined)
      .finally(() => {
        flushing.delete(id);
      });
    flushing.set(id, task);
  };

  const reclaim = async (id: string): Promise<void> => {
    await flushing.get(id);
    const entries = messages.get(id) ?? [];
    for (const entry of [...entries]) {
      if (entry.submission === undefined) continue;
      const { deleted } = await call("thread/queue/delete", {
        threadId: id,
        queuedSubmissionId: entry.submission,
      });
      if (deleted === true) delete entry.submission;
      else if (deleted === false) {
        const index = entries.indexOf(entry);
        if (index >= 0) entries.splice(index, 1);
      } else throw new Error("Codex did not confirm if it took the queued message");
    }
  };

  const reportThread = (thread: CodexObject, admitted: boolean, cwd: string): void => {
    const id = thread.id;
    if (typeof id !== "string" || !CODEX_THREAD_ID.test(id)) return;
    if (!admitted) deny(id);
    const allowed = !refused.has(id);
    if (allowed) setCodexThreadAdmission(options.directory, id, true);
    const status = codexObject(thread.status)?.type;
    threads.set(id, {
      cwd,
      admitted: allowed,
      foreground: new Map(),
      status: typeof status === "string" ? status : "unknown",
      attached: true,
    });
  };

  const notify = (packet: CodexObject): void => {
    const params = codexObject(packet.params);
    const id = params?.threadId;
    if (packet.method === "thread/started") {
      const thread = codexObject(params?.thread);
      const parent = thread?.parentThreadId;
      if (thread && typeof parent === "string" && typeof thread.cwd === "string") {
        reportThread(
          thread,
          threads.get(parent)?.admitted === true && !refused.has(parent),
          thread.cwd
        );
      }
    }
    if (typeof id !== "string") return;
    if (packet.method === "thread/closed" && id === options.resumeThread) {
      writeFileSync(codexResumeEndedFile(options.directory, id, options.marker), "", {
        mode: 0o600,
      });
      rmSync(resumedRecord, { force: true });
      mayPublishResume = false;
    }
    const thread = threads.get(id);
    if (thread === undefined) return;
    if (packet.method === "item/started") {
      const item = codexObject(params?.item);
      if (item?.type === "commandExecution" && item.source === "unifiedExecStartup" &&
          item.status === "inProgress" && typeof item.id === "string" &&
          typeof item.processId === "string" && typeof params?.turnId === "string" &&
          params.turnId === approvals.activeTurn(id)) {
        thread.foreground.set(item.processId, item.id);
      }
      if (item?.type === "subAgentActivity" && item.kind === "started") {
        reportThread({ id: item.agentThreadId }, thread.admitted && !refused.has(id), thread.cwd);
      }
    } else if (packet.method === "thread/status/changed") {
      const status = codexObject(params?.status)?.type;
      if (typeof status === "string") thread.status = status;
    } else if (packet.method === "thread/closed") {
      thread.status = "notLoaded";
      thread.attached = false;
    } else if (packet.method === "turn/started") {
      delete thread.stoppedTurn;
      const previous = interrupts.get(id);
      const turnId = codexObject(params?.turn)?.id;
      if (previous && previous.turn !== turnId) previous.finish(503);
      if (approvals.activeTurn(id) !== turnId) thread.foreground.clear();
      thread.status = "active";
    } else if (packet.method === "turn/completed") {
      const turn = codexObject(params?.turn);
      const stop = interrupts.get(id);
      if (stop && turn?.id === stop.turn && approvals.activeTurn(id) === stop.turn) {
        if (turn.status !== "interrupted") stop.finish(409);
        else {
          const current = () => interrupts.get(id) === stop && threads.get(id) === thread &&
            acceptsApprovals(id);
          void settleCommands(id, new Map(thread.foreground), current)
            .then(stop.finish, () => stop.finish(503));
        }
      }
      if (turn?.id === approvals.activeTurn(id)) thread.foreground.clear();
    } else if (packet.method === "item/completed") {
      const item = codexObject(params?.item);
      if (item?.type === "commandExecution" && params?.turnId === approvals.activeTurn(id) &&
          typeof item.processId === "string" && thread.foreground.get(item.processId) === item.id)
        thread.foreground.delete(item.processId);
      if (item?.type === "userMessage") {
        const entries = messages.get(id) ?? [];
        const index = entries.findIndex(({ messageId }) => messageId === item.clientId);
        if (index !== -1) entries.splice(index, 1);
      }
    }
    if (thread.status === "idle") flush(id, true);
  };

  const disconnect = (): void => {
    if (stopped) return;
    stopped = true;
    for (const stop of interrupts.values()) stop.finish(503);
    approvals.disconnect();
    opened.reject(dead);
    for (const entry of pending.values()) {
      clearTimeout(entry.timeout);
      entry.reject(dead);
    }
    pending.clear();
    for (const entries of messages.values()) {
      for (const entry of entries)
        if (!entry.reported) entry.finish(new Response(dead.message, { status: 503 }));
    }
    closed.resolve();
    terminal?.close();
  };
  backend.onopen = () => opened.resolve();
  backend.onerror = disconnect;
  backend.onclose = disconnect;
  backend.onmessage = ({ data }) => {
    try {
      const packet = codexObject(JSON.parse(String(data)));
      if (!packet) return;
      if (typeof packet.id === "number" && packet.method === undefined) {
        const entry = pending.get(packet.id);
        if (entry !== undefined) {
          clearTimeout(entry.timeout);
          pending.delete(packet.id);
          entry.resolve(packet);
        }
        return;
      }
      notify(packet);
      const thread = codexObject(packet.params)?.threadId;
      approvals.observe(packet, typeof thread === "string" && acceptsApprovals(thread));
      terminal?.send(String(data));
    } catch {
      disconnect();
    }
  };

  const connectTimeout = setTimeout(disconnect, RPC_TIMEOUT_MS);
  try {
    await opened.promise;
  } catch (error) {
    backend.close();
    throw error;
  } finally {
    clearTimeout(connectTimeout);
  }

  const forward = async (method: string, params: CodexObject): Promise<CodexObject> => {
    if (!RELOADS.includes(method)) {
      const known = typeof params.threadId === "string" ? threads.get(params.threadId) : undefined;
      const previous = known?.status;
      if (method === "turn/start" && known !== undefined) known.status = "active";
      const result = await request(method, params);
      if (
        method === "turn/start" &&
        known?.status === "active" &&
        result.error !== undefined &&
        previous !== undefined
      ) {
        known.status = previous;
      }
      if (method === "thread/unsubscribe" && typeof params.threadId === "string") {
        const thread = threads.get(params.threadId);
        if (thread !== undefined && result.error === undefined) thread.attached = false;
      }
      return result;
    }
    const source = typeof params.threadId === "string" ? params.threadId : undefined;
    const known = source === undefined ? undefined : threads.get(source);
    if (method === "thread/resume" && known?.attached && known.status !== "notLoaded") {
      return request(method, safeThreadConfig(params));
    }
    let cwd = typeof params.cwd === "string" ? resolve(options.cwd, params.cwd) : known?.cwd;
    if (source !== undefined) {
      reloading.add(source);
      if (method === "thread/resume" && known?.admitted && !refused.has(source)) {
        writeFileSync(join(options.directory, source), "checking", { mode: 0o600 });
      }
    } else cwd ??= options.cwd;
    try {
      if (source !== undefined) await reclaim(source);
      if (cwd === undefined && source !== undefined) {
        const found = await call("thread/read", { threadId: source }).catch(
          (): CodexObject => ({})
        );
        const old = codexObject(found.thread);
        if (typeof old?.cwd === "string") cwd = old.cwd;
      }
      const before =
        cwd !== undefined && (await codexConfigurationAdmitted(call, cwd, options.catalog));
      const result = await request(method, safeThreadConfig(params));
      const payload = codexObject(result.result);
      const thread = codexObject(payload?.thread);
      if (thread) {
        const loadedCwd = typeof payload?.cwd === "string" ? payload.cwd : thread.cwd;
        const actual = typeof loadedCwd === "string" ? loadedCwd : (cwd ?? options.cwd);
        const after = await codexConfigurationAdmitted(call, actual, options.catalog);
        reportThread(thread, before && after && actual === cwd, actual);
        if (
          mayPublishResume &&
          method === "thread/resume" &&
          source !== undefined &&
          source === options.resumeThread &&
          thread.id === source &&
          threads.get(source)?.admitted === true &&
          thread.ephemeral === false &&
          typeof thread.path === "string" &&
          isAbsolute(thread.path)
        ) {
          const staged = `${resumedRecord}.tmp`;
          writeFileSync(
            staged,
            JSON.stringify({ thread: source, cwd: actual, transcript: thread.path }),
            { mode: 0o600 }
          );
          renameSync(staged, resumedRecord);
          mayPublishResume = false;
        }
      } else if (source !== undefined && known?.admitted && !refused.has(source)) {
        setCodexThreadAdmission(options.directory, source, true);
      }
      return result;
    } finally {
      if (source !== undefined) {
        reloading.delete(source);
        flush(source);
      }
    }
  };

  const initialise = async (params: CodexObject) => {
    const result = await request("initialize", {
      ...params,
      capabilities: { ...codexObject(params.capabilities), experimentalApi: true },
    });
    if (result.error === undefined) backend.send(JSON.stringify({ method: "initialized" }));
    return result;
  };

  let terminalRequests = Promise.resolve();
  const server = Bun.serve<undefined>({
    unix: join(options.directory, "relay.sock"),
    async fetch(req, server) {
      const path = new URL(req.url).pathname;
      if (path === "/" && terminal === undefined && server.upgrade(req)) return undefined;
      if (req.method !== "POST" || !["/queue", "/side-question", "/inbox", "/approval"].includes(path))
        return new Response(null, { status: 404 });
      server.timeout(req, 0);
      const body = codexObject(await req.json().catch(() => null));
      const id = body?.thread;
      // Lineage belongs to the app server. It can be proven during resume
      // while no thread is admitted yet. This operation publishes no inbox.
      if (path === "/inbox" && body?.standbyPid !== undefined) {
        const pid = body.standbyPid;
        const parent = options.appServer();
        if (stopped || !parent || typeof pid !== "number" || !Number.isSafeInteger(pid) || pid <= 1)
          return new Response(null, { status: 409 });
        if ((id !== undefined || body.directory !== undefined) &&
            (typeof id !== "string" || !CODEX_THREAD_ID.test(id) ||
             body.directory !== join(options.pluginData, "codex-inbox", id)))
          return new Response(null, { status: 409 });
        const identity = await codexStandbyIdentity(parent, pid, options.pluginData, standbys);
        if (!identity) return new Response(null, { status: 409 });
        standbys.set(pid, identity);
        return new Response(null, { status: 204 });
      }
      if (typeof id !== "string" || !CODEX_THREAD_ID.test(id) || stopped)
        return new Response(CODEX_REFUSAL, { status: 409 });
      const thread = threads.get(id);
      if (thread?.admitted !== true || refused.has(id))
        return new Response(CODEX_REFUSAL, { status: 409 });
      if (path === "/approval") {
        const appServer = options.appServer();
        const pid = body?.pid;
        const nonce = body?.nonce;
        if (!appServer || !acceptsApprovals(id) || typeof pid !== "number" ||
            !Number.isSafeInteger(pid) || pid <= 1 || typeof nonce !== "string" ||
            !/^[a-f0-9]{24}$/.test(nonce)) return new Response(null, { status: 409 });
        const unix = join(options.directory, `r-${nonce}`);
        const inbox = inboxes.get(id);
        if (!inbox) return new Response(null, { status: 409 });
        const owner = await codexControlOwner(appServer, pid, unix, inbox, standbys.get(pid));
        // Older plugins translate 409 into "nothing to stop", even during a
        // live turn. A standby that never registered has no control rights.
        if (!owner) return new Response(null, { status: owner === null ? 403 : 409 });
        let control: CodexObject | undefined;
        try {
          const result = await fetch("http://localhost/decision", {
            unix,
            redirect: "error",
            signal: AbortSignal.timeout(AGENT_STREAM_INTERRUPT_ANSWER_MS),
          });
          if (result.ok) control = codexObject(await result.json());
        } catch {
          return new Response(null, { status: 503 });
        }
        if (!control || control.sessionId !== id ||
            await codexControlOwner(appServer, pid, unix, inbox, standbys.get(pid)) !== owner ||
            !acceptsApprovals(id) || inboxes.get(id) !== inbox)
          return new Response(null, { status: 409 });
        if (control.type === "interrupt") {
          const stop = parseAgentStreamInterrupt(control);
          if (!stop) return new Response(null, { status: 409 });
          const pending = interrupts.get(id);
          if (pending) {
            return new Response(null, {
              status: pending.turn === stop.turnId ? await pending.answer : 409,
            });
          }
          if (approvals.activeTurn(id) !== stop.turnId) return new Response(null, { status: 409 });
          const answered = Promise.withResolvers<number>();
          const finish = (status: number) => {
            if (interrupts.get(id)?.finish !== finish) return;
            if (status === 204) thread.stoppedTurn = stop.turnId;
            interrupts.delete(id);
            clearTimeout(timer);
            answered.resolve(status);
          };
          const timer = setTimeout(() => finish(503), AGENT_STREAM_INTERRUPT_ANSWER_MS);
          interrupts.set(id, { turn: stop.turnId, answer: answered.promise, finish });
          // The RPC result only acknowledges the request. Wait for Codex's
          // interrupted completion on this connection before saying it stopped.
          void call("turn/interrupt", { threadId: id, turnId: stop.turnId }).catch(() => finish(503));
          return new Response(null, { status: await answered.promise });
        }
        const decision = parseAgentStreamApprovalDecision(control, id);
        if (decision === null || approvals.browser(id, decision) !== "submitted")
          return new Response(null, { status: 409 });
        return new Response(null, { status: 204 });
      }
      if (path === "/inbox") {
        const directory = body?.directory;
        if (
          typeof directory !== "string" ||
          !isAbsolute(directory) ||
          basename(directory) !== id ||
          basename(dirname(directory)) !== "codex-inbox"
        ) {
          return new Response(null, { status: 400 });
        }
        if (directory !== join(options.pluginData, "codex-inbox", id)) {
          return new Response(null, { status: 409 });
        }
        inboxes.set(id, directory);
        return new Response(null, { status: 204 });
      }
      if (path === "/side-question") {
        if (
          !reloading.has(id) &&
          (await codexConfigurationAdmitted(call, thread.cwd, options.catalog)) &&
          threads.get(id) === thread && !reloading.has(id) && !refused.has(id) && !stopped
        ) {
          return new Response(null, { status: 204 });
        }
        return new Response(CODEX_REFUSAL, { status: 409 });
      }
      if (
        typeof body?.text !== "string" ||
        typeof body.messageId !== "string" ||
        !CODEX_THREAD_ID.test(body.messageId) ||
        body.messageId[14] !== "7"
      ) {
        return new Response(null, { status: 400 });
      }
      const result = Promise.withResolvers<Response>();
      const entry: HeldMessage = {
        text: body.text,
        messageId: body.messageId,
        afterStop: thread.stoppedTurn,
        finish: result.resolve,
        reported: false,
      };
      const entries = messages.get(id) ?? [];
      entries.push(entry);
      messages.set(id, entries);
      flush(id);
      return result.promise;
    },
    websocket: {
      open: (socket) => {
        terminal = socket;
      },
      close: (socket) => {
        if (terminal === socket) terminal = undefined;
      },
      message(socket, raw) {
        let packet: CodexObject | undefined;
        try {
          packet = codexObject(JSON.parse(String(raw)));
        } catch {
          return;
        }
        if (packet === undefined) return;
        const { method, id } = packet;
        if (typeof method !== "string") {
          if (id !== undefined) approvals.terminal(packet);
          return;
        }
        const accountChange =
          method.startsWith("account/login") ||
          method === "accountSession/switch" ||
          method === "account/logout";
        if (id === undefined) {
          if (method !== "initialized" && !accountChange) backend.send(String(raw));
          return;
        }
        const params = codexObject(packet.params) ?? {};
        terminalRequests = terminalRequests.then(async () => {
          try {
            if (accountChange) {
              throw new Error("Sign in or switch accounts outside `dispatch codex`.");
            }
            let result: CodexObject;
            if (method === "initialize") {
              initialising ??= initialise(params);
              result = await initialising;
            } else result = await forward(method, params);
            socket.send(JSON.stringify({ ...result, id }));
          } catch (error) {
            socket.send(
              JSON.stringify({
                id,
                error: {
                  code: -32000,
                  message: error instanceof Error ? error.message : String(error),
                },
              })
            );
          }
        });
      },
    },
  });
  return {
    closed: closed.promise,
    close() {
      disconnect();
      backend.close();
      server.stop(true);
    },
  };
}
