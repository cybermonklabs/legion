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
import { type DispatchCommand, dispatchCommandOf } from "./dispatch-commands/table";
import { ToolInputError } from "./tool-input-errors";

// What this module has always offered its callers, from the modules the command dispatcher is
// split into: the handlers are reached through the table alone, so none of them imports this one.
// Code an Oh My Pi plugin bundles imports each of these from the module that defines it instead:
// this module imports the command table, whose entries are calls the bundler cannot prove free of
// effects, so an import of this one puts every command's handler in the bundle.
export { adviceMemory, resetAdviceMemory } from "./dispatch-commands/advice";
export type {
  CheckedCall,
  DispatchCallCheckInput,
  DispatchToolResult,
  ExecuteDispatchToolInput,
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
  readDocumentBlocks,
  resolveIssueDocument,
  resolveIssueDocumentId,
} from "./dispatch-commands/document-targets";
export { dispatchRefFromUrl, linkBaseOf } from "./dispatch-commands/links";
export { formatOpenAsksSummary, positionText } from "./dispatch-commands/render-item";
// The reader of a `dispatch://` reference the commands read theirs with, for a host that takes one
// of its own: the `legion` tool's register_gate basis names its issue's document by one.
export { parseDispatchRef } from "./dispatch-owner";
export { checkDispatchCall, dispatchServerUrls, dryRunAsksDispatch };

/** Validate and execute one native Dispatch tool against the JSON HTTP API. */
export async function executeDispatchTool(
  input: ExecuteDispatchToolInput
): Promise<DispatchToolResult> {
  // One validation pass: owner resolution, the strict schema, the cross-field hand checks and the
  // picture files; the call is refused once with every problem listed, or proceeds with arguments
  // the schema has fully validated (unknown keys and wrong types are impossible in a handler, so
  // structured arguments only need the contract's shape named). A `ref` at an address of the
  // server the command is not configured with is read against the origins the server names. The
  // command reads `GET /api/v1/whoami` once: the check's read of the origins, where it makes one,
  // is the read a read command makes first (`readAtCut`). A failed read is not kept, so the later
  // read tries again.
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
  // A dry run reaches a command only where the command answers it (`dryRunAsksDispatch`: a
  // `dispatch result` record): run as one, any other command would make its write.
  if (input.dryRun === true && !dryRunAsksDispatch(input.tool, checked.args)) {
    throw new Error(`dispatch ${input.tool}'s dry run runs no command`);
  }
  // The check reads the tool's own schema, so an unknown tool is already refused by the time this
  // runs; the lookup can still miss, so the name stays in the message. A spec that binds its
  // routes is served by the one generic command that calls them.
  const command: DispatchCommand | undefined = dispatchCommandOf(input.tool);
  if (command === undefined) throw new Error(`Unknown Dispatch tool: ${input.tool}`);
  const session = sessionContext(input, checked);
  // `dispatch_whoami` and `dispatch_limits` answer from the session alone; every other command
  // that reads no cut is handed the context that resolves this call's origin.
  if (!command.reads) {
    return command.origin === "none"
      ? command.run(session)
      : command.run(await commandContext(session));
  }
  // A read command reads whoami before any other request: a token's cut replaces `--as-of`
  // (dispatch://INFRA-4620). The owner a call names resolves at the cut too, and a document it
  // names resolves among the retired ones too (`commandContext`).
  const reading = await readAtCut(session, whoami);
  const result =
    command.origin === "none"
      ? await command.run({ ...session, reading })
      : await command.run({ ...(await commandContext(session, reading)), reading });
  // A call whose whole output is one JSON object (`printsJson`) carries the cut's line as a
  // warning, so a program parses its text whole at a cut too.
  return withLeftOut(result, reading.cut, printsJson(checked.args));
}
