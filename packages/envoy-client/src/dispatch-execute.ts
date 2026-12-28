import type { WhoamiResponse } from "@legion/contracts";
import { printsJson, readAtCut, withLeftOut } from "./dispatch-commands/as-of";
import { checkDispatchCall, dispatchServerUrls } from "./dispatch-commands/check";
import { commandContext } from "./dispatch-commands/command-context";
import {
  type DispatchToolResult,
  dispatchClientFor,
  type ExecuteDispatchToolInput,
  sessionContext,
} from "./dispatch-commands/context";
import { dryRunAsksDispatch } from "./dispatch-commands/result-commands";
import {
  type DispatchCommand,
  type DispatchToolName,
  dispatchCommands,
} from "./dispatch-commands/table";
import { ToolInputError } from "./tool-input-errors";

export { adviceMemory, resetAdviceMemory } from "./dispatch-commands/advice";
export type {
  CheckedCall,
  DispatchCallCheckInput,
  DispatchToolResult,
  ExecuteDispatchToolInput,
  VerifiedDocumentId,
} from "./dispatch-commands/context";
export { asObject } from "./dispatch-commands/context";
export {
  OPEN_BLOCK_ASK_THE_HUMAN,
  OPEN_BLOCK_SETTLES,
  OPEN_BLOCK_WAIVED,
  refuseOpenDecisionBlocks,
} from "./dispatch-commands/decision-blocks";
export type {
  DocumentBlock,
  DocumentBlocks,
  DocumentTarget,
  DocumentTargetContext,
} from "./dispatch-commands/document-targets";
export {
  issueDocumentById,
  readDocumentBlocks,
  resolveIssueDocument,
  resolveIssueDocumentId,
  resolveProjectDocument,
} from "./dispatch-commands/document-targets";
export { dispatchRefFromUrl, linkBaseOf } from "./dispatch-commands/links";
export { normalizeUUID } from "./dispatch-commands/refs";
export { formatOpenAsksSummary, positionText } from "./dispatch-commands/render-item";
export { type ParsedDispatchRef, parseDispatchRef } from "./dispatch-owner";
export { checkDispatchCall, dispatchServerUrls, dryRunAsksDispatch };

export async function executeDispatchTool(
  input: ExecuteDispatchToolInput
): Promise<DispatchToolResult> {
  let identity: Promise<WhoamiResponse> | undefined;
  const whoami = (): Promise<WhoamiResponse> => {
    identity ??= dispatchClientFor(input)
      .whoami()
      .catch((error: unknown) => {
        identity = undefined;
        throw error;
      });
    return identity;
  };
  const checked = await checkDispatchCall({
    ...input,
    serverUrls: dispatchServerUrls(input.config),
    whoami,
  });
  if (checked.problems.length > 0) throw new ToolInputError(input.tool, checked.problems);
  if (input.dryRun === true && !dryRunAsksDispatch(input.tool, checked.args)) {
    throw new Error(`dispatch ${input.tool}'s dry run runs no command`);
  }
  const command: DispatchCommand | undefined = dispatchCommands[input.tool as DispatchToolName];
  if (command === undefined) throw new Error(`Unknown Dispatch tool: ${input.tool}`);
  const session = sessionContext(input, checked);
  if (!command.reads) {
    return command.origin === "none"
      ? command.run(session)
      : command.run(await commandContext(session));
  }
  const reading = await readAtCut(session, whoami);
  const result =
    command.origin === "none"
      ? await command.run({ ...session, reading })
      : await command.run({ ...(await commandContext(session, reading)), reading });
  return withLeftOut(result, reading.cut, printsJson(checked.args));
}
