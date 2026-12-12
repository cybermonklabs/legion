import type { WritingRulesSettings } from "@legion/contracts";
import { commandName } from "./dispatch-command";
import { type DispatchClient, DispatchWriteHeld } from "./dispatch-http";
import {
  claimWritingRules,
  readWritingRulesSettings,
  releaseWritingRulesClaim,
  saveWritingRulesSettings,
  type WritingRulesSettingsRead,
  writingRulesCompactions,
  writingRulesShown,
} from "./dispatch-session-state";
import { messageFor } from "./errors";

/** The commands whose first write can be an ask, a new issue, a comment or a message;
 *  `writingRulesWrite` decides each call by the write it holds. */
export const WRITING_RULES_COMMANDS: Readonly<Record<string, true>> = {
  dispatch_ask: true,
  dispatch_issue: true,
  dispatch_comment: true,
  dispatch_message: true,
  dispatch_edit_ask: true,
  dispatch_edit_comment: true,
  dispatch_edit_message: true,
  dispatch_request_approval: true,
  dispatch_suggest: true,
  dispatch_send_to_agent: true,
  dispatch_issue_update: true,
  dispatch_api: true,
};

export const WRITING_RULES_SETTINGS_MS = 10 * 60_000;

/** Only `/api/v1` routes: no command writes a v2 route, and `dispatch api` refuses one. A
 *  broadcast sends a message as `send_to_agent` does, so its body needs no field of prose. */
export function writingRulesWrite(method: string, path: string, body: unknown): boolean {
  if (method !== "POST" && method !== "PATCH" && method !== "PUT") return false;
  if (!path.startsWith("/api/v1/")) return false;
  if (method === "POST" && path === "/api/v1/broadcasts") return true;
  if (typeof body !== "object" || body === null || Array.isArray(body)) return false;
  const fields = body as Record<string, unknown>;
  if (method === "POST" && path === "/api/v1/issues") {
    return typeof fields.title === "string";
  }
  if (method === "POST" && /\/approval-requests$/.test(path)) {
    return typeof fields.summary === "string";
  }
  return (
    /\/(?:asks|comments|messages|suggestions)(?:\/[^/]+(?:\/(?:reply|replies))?)?$/.test(path) &&
    ["question", "options", "body", "suggestion", "replace_with"].some((field) =>
      Object.hasOwn(fields, field)
    )
  );
}

/** Whether a call of `tool` with `args` can make a first write of the four kinds, read from its
 *  arguments before any request: an issue update posts one only with a reason, and `dispatch api`
 *  sends just the method, path and body it names. */
export function writingRulesCall(tool: string, args: Readonly<Record<string, unknown>>): boolean {
  if (WRITING_RULES_COMMANDS[tool] !== true) return false;
  if (tool === "dispatch_issue_update") return args.reason !== undefined;
  if (tool !== "dispatch_api") return true;
  const { method, path, body } = args;
  return (
    typeof method === "string" &&
    typeof path === "string" &&
    writingRulesWrite(
      method,
      path.split("?", 1)[0] ?? "",
      jsonObject(typeof body === "string" ? body : null)
    )
  );
}

export interface WritingRulesCall {
  readonly tool: string;
  readonly args: Readonly<Record<string, unknown>>;
  readonly dir: string;
  readonly client: DispatchClient;
  /** Built with retryNoRoute false: an older server's first no-route answer decides. */
  readonly settingsClient: DispatchClient;
  readonly passesCheck: () => Promise<boolean>;
  readonly heldRun: () => Promise<unknown>;
  readonly now: number;
  readonly warn: (line: string) => void;
}

/** Refuse only when this process owns the count's claim and has the actual reader's rules.
 *  A failed settings read is not cached. A failed rules request releases only our own claim.
 *  Neither failure prevents the real command from running. */
export async function writingRulesRefusal(call: WritingRulesCall): Promise<string | undefined> {
  if (!writingRulesCall(call.tool, call.args)) return undefined;
  const kept = readWritingRulesSettings(call.dir);
  const count = writingRulesCompactions(call.dir);
  if (writingRulesShown(call.dir, count)) return undefined;
  const age = kept === undefined ? Number.NaN : call.now - Date.parse(kept.readAt);
  const fresh =
    kept !== undefined && age >= 0 && age < WRITING_RULES_SETTINGS_MS ? kept : undefined;
  if (fresh?.refusal === false) return undefined;
  if (!(await call.passesCheck())) return undefined;
  const settings = fresh ?? (await askedSettings(call));
  if (settings?.refusal !== true) return undefined;
  let held: DispatchWriteHeld;
  try {
    await call.heldRun();
    return undefined;
  } catch (error) {
    if (!(error instanceof DispatchWriteHeld)) return undefined;
    held = error;
  }
  const path = new URL(held.url).pathname;
  const body = jsonObject(held.body);
  if (!writingRulesWrite(held.method, path, body)) return undefined;
  try {
    if (!claimWritingRules(call.dir, count)) return undefined;
  } catch (error) {
    call.warn(
      `dispatch: could not claim the written rules for this call: ${messageFor(error).replaceAll("\n", " ")}`
    );
    return undefined;
  }
  let text: string;
  try {
    const answer = await call.client.writingRules({
      route: `${held.method} ${path}`,
      body,
    });
    if (answer.text.trim() === "") throw new Error("Dispatch returned no rules text");
    text = answer.text;
  } catch {
    try {
      releaseWritingRulesClaim(call.dir, count);
    } catch (error) {
      call.warn(
        `dispatch: could not remove this call's written-rules claim: ${messageFor(error).replaceAll("\n", " ")}`
      );
    }
    return undefined;
  }
  return [
    `dispatch ${commandName(call.tool)} was not called: this is the first write of this session, or the first write after a compaction.`,
    "Read the rules below before you send text that a person reads.",
    "1. Compare each sentence of your text with the rules.",
    "2. Change each sentence that does not obey a rule.",
    "3. Run the command again with the changed text.",
    "",
    text.trimEnd(),
  ].join("\n");
}

async function askedSettings(
  call: WritingRulesCall
): Promise<WritingRulesSettingsRead | undefined> {
  let answer: WritingRulesSettings | null;
  try {
    answer = await call.settingsClient.writingRulesSettings();
  } catch {
    return undefined;
  }
  const read = { readAt: new Date(call.now).toISOString(), refusal: answer?.refusal === "on" };
  try {
    saveWritingRulesSettings(call.dir, read);
  } catch {
    // The next call asks again when its cache could not be saved.
  }
  return read;
}

function jsonObject(text: string | null): Record<string, unknown> {
  if (text === null) return {};
  try {
    const value: unknown = JSON.parse(text);
    return typeof value === "object" && value !== null && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : {};
  } catch {
    return {};
  }
}
