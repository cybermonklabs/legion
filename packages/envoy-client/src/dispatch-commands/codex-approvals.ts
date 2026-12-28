import { isDeepStrictEqual } from "node:util";
import type { AgentStreamApprovalDecision, AgentStreamToolApproval } from "@legion/contracts";
import { CODEX_THREAD_ID, type CodexObject, codexObject } from "../codex-dispatch";

type Decider = NonNullable<AgentStreamToolApproval["decider"]>;
type NativeId = number | string;
type Verdict = "approved" | "denied" | "cancelled" | "unknown";

interface Request {
  readonly rpcId: NativeId;
  readonly thread: string;
  readonly family: "command" | "file" | "mcp" | "writeStdin";
  readonly approval: AgentStreamToolApproval & { state: "pending" };
  readonly callback?: string;
  submitted?: Verdict;
  decider?: Decider;
  resolved: boolean;
}

interface Turn {
  readonly id: string;
  readonly items: Map<string, CodexObject>;
  readonly seen: Set<NativeId>;
}

function nativeRequest(
  thread: string,
  turn: Turn,
  rpcId: NativeId,
  method: string,
  params: CodexObject
): Request | undefined {
  const { itemId, approvalId, kind } = params;
  let toolCallId: string;
  let toolName: string;
  let input: unknown;
  let family: Request["family"];
  switch (method) {
    case "item/commandExecution/requestApproval":
      if (
        (kind !== "command" && kind !== "writeStdin") ||
        typeof itemId !== "string" || !itemId ||
        typeof params.command !== "string" || !params.command ||
        params.networkApprovalContext != null ||
        (params.availableDecisions != null &&
          (!Array.isArray(params.availableDecisions) || !params.availableDecisions.includes("accept"))) ||
        (kind === "writeStdin" && (typeof approvalId !== "string" || !approvalId))
      ) return;
      family = kind;
      toolCallId = itemId;
      toolName = kind === "command" ? "exec_command" : "write_stdin";
      input = params;
      break;
    case "item/fileChange/requestApproval": {
      if (typeof itemId !== "string" || !itemId) return;
      const item = turn.items.get(itemId);
      if (item?.type !== "fileChange" || !Array.isArray(item.changes) || !item.changes.length) return;
      for (const change of item.changes) {
        const part = codexObject(change);
        if (typeof part?.path !== "string" || !part.path || typeof part.diff !== "string") return;
      }
      family = "file";
      toolCallId = itemId;
      toolName = "apply_patch";
      input = { changes: item.changes };
      break;
    }
    case "mcpServer/elicitation/request": {
      const meta = codexObject(params._meta);
      if (
        params.mode !== "form" || meta?.codex_approval_kind !== "mcp_tool_call" ||
        typeof meta.tool_name !== "string" || !meta.tool_name ||
        typeof params.serverName !== "string" || !params.serverName
      ) return;
      // The pinned elicitation has no item ID. Never guess between simultaneous calls.
      let match: string | undefined;
      for (const [id, item] of turn.items) {
        if (
          item.type !== "mcpToolCall" || item.server !== params.serverName ||
          item.tool !== meta.tool_name || item.environmentId !== params.environmentId ||
          !isDeepStrictEqual(item.arguments, meta.tool_params ?? null)
        ) continue;
        if (match !== undefined) return;
        match = id;
      }
      if (match === undefined) return;
      family = "mcp";
      toolCallId = match;
      toolName = `mcp__${params.serverName}__${meta.tool_name}`;
      input = meta.tool_params ?? null;
      break;
    }
    default:
      return;
  }
  return {
    thread,
    rpcId,
    family,
    resolved: false,
    ...(typeof approvalId === "string" && { callback: approvalId }),
    approval: { id: crypto.randomUUID(), turnId: turn.id, toolCallId, toolName, input, state: "pending" },
  };
}

function submittedVerdict(request: Request, result: CodexObject | undefined): Verdict {
  const decision = request.family === "mcp" ? result?.action : result?.decision;
  switch (decision) {
    case "accept":
    case "acceptForSession":
      return "approved";
    case "decline":
      return "denied";
    case "cancel":
      return "cancelled";
    default:
      return codexObject(decision)?.acceptWithExecpolicyAmendment ? "approved" : "unknown";
  }
}

function completed(request: Request, item: CodexObject): Verdict | undefined {
  if (request.family === "writeStdin" || (request.family === "command" && request.callback)) return;
  if (request.family === "mcp") {
    if (item.type !== "mcpToolCall") return;
    const error = codexObject(item.error)?.message;
    if (error === "user rejected MCP tool call") return "denied";
    if (error === "user cancelled MCP tool call" || error === "MCP tool call cancelled before approval")
      return "cancelled";
    return item.status === "completed" || item.result != null ? "approved" : "unknown";
  }
  if (item.type !== (request.family === "file" ? "fileChange" : "commandExecution")) return;
  if (item.status === "declined") return request.submitted === "cancelled" ? "cancelled" : "denied";
  if (item.status === "completed" || (item.status === "failed" && item.exitCode != null)) return "approved";
  return "unknown";
}

export function codexApprovals(
  send: (raw: string) => void,
  publish: (
    thread: string,
    approval: AgentStreamToolApproval,
    stdinDenial?: { callId: string; decider?: Decider }
  ) => void
) {
  const turns = new Map<string, Turn>();
  const requests = new Map<NativeId, Request>();
  const localOnly = new Set<NativeId>();

  const finish = (request: Request, state: Verdict): void => {
    requests.delete(request.rpcId);
    if (state === "unknown" && request.resolved) return;
    const { id, turnId, toolCallId, toolName, input } = request.approval;
    const fields = { id, turnId, toolCallId, toolName, input };
    if (state === "approved" || state === "denied") {
      const decider = request.submitted === state ? request.decider : undefined;
      publish(request.thread, { ...fields, state, ...(decider && { decider }) });
    } else publish(request.thread, { ...fields, state });
  };

  const closeTurn = (thread: string, cancelled: boolean): void => {
    turns.delete(thread);
    for (const request of requests.values()) {
      if (request.thread === thread) finish(request, cancelled ? "cancelled" : "unknown");
    }
  };

  // Both response paths cross this synchronous boundary, before the single backend write.
  const submit = (request: Request, packet: CodexObject, decider: Decider): boolean => {
    if (request.submitted !== undefined || request.resolved) return false;
    request.submitted = submittedVerdict(request, codexObject(packet.result));
    request.decider = decider;
    const raw = JSON.stringify(packet);
    try {
      send(raw);
      return true;
    } catch {
      finish(request, "unknown");
      return false;
    }
  };

  const observe = (packet: CodexObject, admitted = true): void => {
    const { id, method } = packet;
    if (typeof method !== "string") return;
    const params = codexObject(packet.params);
    const thread = params?.threadId;
    const rpcId = typeof id === "string" || typeof id === "number" ? id : undefined;
    if (rpcId !== undefined) {
      if (requests.has(rpcId) || localOnly.has(rpcId)) return;
      localOnly.add(rpcId);
    }
    if (!params || typeof thread !== "string" || !CODEX_THREAD_ID.test(thread)) return;
    const turn = turns.get(thread);
    const nativeTurn = codexObject(params.turn);
    if (method === "turn/started" && typeof nativeTurn?.id === "string" && nativeTurn.id) {
      if (turn?.id === nativeTurn.id) return;
      if (turn) closeTurn(thread, false);
      turns.set(thread, { id: nativeTurn.id, items: new Map(), seen: new Set() });
      return;
    }
    if (method === "thread/closed") {
      closeTurn(thread, false);
      return;
    }
    if (method === "serverRequest/resolved") {
      const key = params.requestId;
      if (typeof key !== "number" && typeof key !== "string") return;
      localOnly.delete(key);
      const request = requests.get(key);
      if (!request || request.thread !== thread || request.resolved) return;
      request.resolved = true;
      // This notification carries no verdict. Stdin denial has no separate completed
      // item either: the plugin joins the callback to write_stdin's native result.
      const denial = request.family === "writeStdin" && request.submitted === "denied" && request.callback
        ? { callId: request.callback, ...(request.decider && { decider: request.decider }) }
        : undefined;
      publish(thread, { ...request.approval, state: "unknown" }, denial);
      return;
    }
    if (!turn) return;
    if (method === "turn/completed" && nativeTurn?.id === turn.id) {
      closeTurn(thread, nativeTurn.status === "interrupted");
      return;
    }
    if (params.turnId !== turn.id) return;
    if (rpcId !== undefined && turn.seen.has(rpcId)) {
      localOnly.delete(rpcId);
      return;
    }
    const item = codexObject(params.item);
    if (method === "item/started" && item?.status === "inProgress" && typeof item.id === "string" &&
        (item.type === "fileChange" || item.type === "mcpToolCall")) {
      turn.items.set(item.id, item);
      return;
    }
    if (method === "item/fileChange/patchUpdated" && typeof params.itemId === "string") {
      const previous = turn.items.get(params.itemId);
      if (previous?.type !== "fileChange" || isDeepStrictEqual(previous.changes, params.changes)) return;
      turn.items.set(params.itemId, { ...previous, changes: params.changes });
      for (const request of requests.values()) {
        if (request.thread === thread && request.approval.toolCallId === params.itemId && !request.resolved) {
          if (request.submitted === undefined) localOnly.add(request.rpcId);
          finish(request, "unknown");
        }
      }
      return;
    }
    if (rpcId !== undefined) {
      if (!admitted) return;
      const request = nativeRequest(thread, turn, rpcId, method, params);
      if (!request) return;
      if (request.family === "writeStdin") {
        for (const previous of requests.values()) {
          if (previous.thread !== thread || !previous.resolved ||
              previous.approval.toolCallId !== request.approval.toolCallId) continue;
          if (previous.family === "command" && previous.callback === undefined) {
            finish(previous, "approved");
          } else if (previous.family === "writeStdin") {
            // Codex serializes writes to the same process. A later interaction
            // can no longer confirm the callback that preceded this one.
            finish(previous, "unknown");
          }
        }
      }
      localOnly.delete(rpcId);
      turn.seen.add(rpcId);
      requests.set(rpcId, request);
      publish(thread, request.approval);
      return;
    }
    if (method === "item/completed" && typeof item?.id === "string") turn.items.delete(item.id);
    for (const request of requests.values()) {
      if (request.thread !== thread) continue;
      const callId = request.approval.toolCallId;
      if (method === "item/completed" && item?.id === callId) {
        const verdict = completed(request, item);
        if (verdict) finish(request, verdict);
      } else if (request.resolved && params.itemId === callId) {
        if (request.family === "command" && request.callback === undefined &&
            method === "item/commandExecution/outputDelta") {
          finish(request, "approved");
        } else if (request.family === "writeStdin" &&
                   method === "item/commandExecution/terminalInteraction" &&
                   request.submitted === "approved" &&
                   typeof params.processId === "string" &&
                   typeof params.stdin === "string" && params.stdin !== "") {
          const command = codexObject(request.approval.input)?.command;
          if (typeof command === "string" && command.startsWith(`write_stdin --session-id ${params.processId} `))
            finish(request, "approved");
        }
      }
    }
  };

  return {
    observe,
    activeTurn(thread: string) {
      return turns.get(thread)?.id;
    },
    browser(thread: string, decision: AgentStreamApprovalDecision) {
      if (decision.reason !== undefined || turns.get(thread)?.id !== decision.turnId) return "refused";
      for (const request of requests.values()) {
        if (request.thread !== thread || request.approval.id !== decision.requestId ||
            request.approval.turnId !== decision.turnId) continue;
        const action = decision.decision === "approve" ? "accept" : "decline";
        const result = request.family === "mcp"
          ? { action, content: action === "accept" ? {} : null, _meta: null }
          : { decision: action };
        return submit(request, { id: request.rpcId, result }, decision.actor) ? "submitted" : "refused";
      }
      return "refused";
    },
    terminal(packet: CodexObject) {
      const id = packet.id;
      if (typeof id !== "number" && typeof id !== "string") return;
      const request = requests.get(id);
      if (request) submit(request, packet, { kind: "terminal" });
      else if (localOnly.delete(id)) send(JSON.stringify(packet));
    },
    disconnect() {
      for (const thread of turns.keys()) closeTurn(thread, false);
      localOnly.clear();
    },
  };
}
