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

/** The four CLI commands that show the reader's rules before their first write. */
export const WRITING_RULES_COMMANDS: Readonly<Record<string, true>> = {
  dispatch_ask: true,
  dispatch_issue: true,
  dispatch_comment: true,
  dispatch_message: true,
};

export const WRITING_RULES_SETTINGS_MS = 10 * 60_000;

export interface WritingRulesCall {
  readonly tool: string;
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
  if (WRITING_RULES_COMMANDS[call.tool] !== true) return undefined;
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
      route: `${held.method} ${new URL(held.url).pathname}`,
      body: jsonObject(held.body),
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
