// biome-ignore-all lint/suspicious/noTemplateCurlyInString: The expected values hold TypeScript source, not interpolation.

import { expect, test } from "bun:test";
import { resolve } from "node:path";
import * as ts from "typescript";

import { calleeName, readProgram, text, where } from "./composer-census/program";

const fallback = "DEFAULT_WRITE_WHAT";
const boardMoveWhat = "({ key }: BoardMoveVariables) => `the move of ${key}`";
const answerWhat =
  '(press) => { const { what } = surfaceOf(press); return typeof what === "function" ? what(press) : what; }';

// The “Every write and its words” table. Keys name bindings or helpers, not line numbers.
// readProgram already excludes app-sign-out-fixture.tsx as test support.
const expected: ReadonlyMap<string, string | null> = new Map([
  ["app.tsx#signOut", null], // Sign-out is not kept, so it has no what.
  ["features/agent-view/AgentConversationPage.tsx#switchWrite", '"the switch"'],
  ["features/agent-view/AgentConversationPage.tsx#stopWrite", "STOPPED_TURN_STOP_WORDS.what"],
  ["features/agents/AgentsPage.tsx#useAgentDeliveryRetry", fallback],
  ["features/agents/AgentsPage.tsx#clear", fallback],
  ["features/agents/BroadcastPage.tsx#retry", fallback],
  ["features/agents/broadcast-queue.ts#enqueueBroadcast", fallback],
  ["features/agents/pins.ts#{ mutateAsync }", fallback],
  ["features/architecture/ArchitecturePage.tsx#refresh", fallback],
  [
    "features/artifacts/ArtifactUpload.tsx#useDraftUploadWithCounter.upload",
    "STOPPED_UPLOAD_WORDS.what",
  ],
  ["features/artifacts/ArtifactUpload.tsx#useArtifactUpload.upload", '"the upload"'],
  ["features/artifacts/CreateDocument.tsx#create", "(title) => `the document “${title}”`"],
  ["features/artifacts/DocumentWayBack.tsx#rename", "({ name }) => `the title “${name}”`"],
  ["features/artifacts/DocumentWayBack.tsx#remove", "({ name }) => `the delete of “${name}”`"],
  ["features/ask-body/DeclineControl.tsx#inbox", "ASK_DECLINE_WORDS.stopped.what"],
  ["features/ask-body/DeclineControl.tsx#OwnDeclineControl", "options"],
  ["features/ask-body/useAskRewrite.ts#rewriting", fallback],
  ["features/conversation/ConversationCards.tsx#ConversationReply.retry", fallback],
  ["features/conversation/ConversationCards.tsx#CommentTurn.retry", fallback],
  ["features/conversation/ConversationCards.tsx#TargetedMessageTurn.retry", fallback],
  // Both cards' delivery Retry: each card passes its own words, and this call forwards them.
  ["features/conversation/ConversationCards.tsx#useDeliveryAgain", "what"],
  [
    "features/conversation/held-sends.ts#send",
    'owner.kind === "session" || request.replyTo?.parentKind === "message" ? "your message" : request.replyTo !== null ? "your reply" : "your comment"',
  ],
  ["features/credentials/CredentialRequestsSection.tsx#dismiss", '"the dismissal of this request"'],
  ["features/credentials/MachineLoginPage.tsx#lookup", '"the lookup of that code"'],
  ["features/credentials/MachineLoginPage.tsx#approve", '"the approval"'],
  ["features/credentials/MachineLoginPage.tsx#deny", '"the denial"'],
  ["features/credentials/RevocableList.tsx#mutation", "(row) => `the revoke of ${rowName(row)}`"],
  [
    "features/decision-card/useDecisionWrites.ts#keep",
    "`${stopped.keep.before}${name}${stopped.keep.after}`",
  ],
  ["features/decision-card/useDecisionWrites.ts#send", "stopped.change"],
  ["features/delivery/DeliverySettingsForm.tsx#save", '"the delivery settings"'],
  ["features/delivery/SessionGroupsEditor.tsx#save", "(change) => change.what"],
  ["features/doc/ApprovalChip.tsx#review", "REVIEW_WORDS.what"],
  ["features/doc/ProofDocument.tsx#nameVersion", '"the new version"'],
  ["features/doc/ProofDocument.tsx#rebuild", "`the rebuild of ${artifact.name}`"],
  [
    "features/document/DocumentPage.tsx#unsubscribe",
    "({ name }) => `this agent's unsubscribe from “${name}”`",
  ],
  ["features/inbox/ApprovalRequestReview.tsx#approve", "APPROVAL_REQUEST_WORDS.what"],
  ["features/inbox/AskRecipients.tsx#unfollow", '"the unfollow"'],
  ["features/inbox/AskRecipients.tsx#unsubscribe", '"the unsubscribe"'],
  ["features/inbox/AskThread.tsx#inbox", "REPLY_WORDS.what"],
  ["features/inbox/AskThread.tsx#own", "options.what"],
  ["features/inbox/ComposeDialog.tsx#ComposeDialog.sendBroadcast", "SEND_KIND_WORDS.message.what"],
  [
    "features/inbox/ComposeDialog.tsx#ComposeDialog.sendIssueComment",
    "SEND_KIND_WORDS[sendKind(request)].what",
  ],
  ["features/inbox/DoneControls.tsx#write", '"the Agree mark"'],
  ["features/inbox/ask-writes.ts#{ again, mutate, owns, stopped }", "options"],
  ["features/inbox/define-write.ts#runningDefine", fallback],
  ["features/inbox/ThreadRowCard.tsx#markRead", `"this thread's read mark"`],
  ["features/inbox/mark-all.ts#write", '"the read mark"'],
  // These forwarding calls are exempt from supplying their own words, not from forwarding them.
  ["features/inbox/outstanding-answers.ts#own", "options"],
  ["features/inbox/outstanding-answers.ts#useOutstandingAnswerWrite", "options"],
  ["features/inbox/outstanding-answers.ts#useOwnAnswerWrite", answerWhat],
  ["features/inbox/outstanding-answers.ts#writes", answerWhat],
  ["features/inbox/useAskAnswerForm.ts#mutation", "ASK_FORM_WORDS.stopped.answer"],
  ["features/inbox/useAskAnswerForm.ts#clarification", "ASK_FORM_WORDS.stopped.clarification"],
  ["features/inbox/useAskHandOn.ts#mutation", "HAND_ON_STOPPED_WORDS.what"],
  ["features/inbox/useAskHandOn.ts#writes", "HAND_ON_STOPPED_WORDS.what"],
  [
    "features/inbox/useAskSnooze.tsx#writes",
    "({ until }: AskSnoozePress) => until === null ? SNOOZE_STOPPED_WORDS.unsnooze : SNOOZE_STOPPED_WORDS.snooze",
  ],
  [
    "features/inbox/useAskSnooze.tsx#useAskSnoozeMany",
    "until === null ? SNOOZE_STOPPED_WORDS.unsnooze : SNOOZE_STOPPED_WORDS.snooze",
  ],
  ["features/inbox/useInboxDismiss.ts#write", "dismissWhat"],
  ["features/issue-page/DecisionActions.tsx#keep", fallback],
  ["features/issue-page/DecisionActions.tsx#send", '"your change"'],
  ["features/issue-page/FocusedNodeFacts.tsx#retry", fallback],
  ["features/issue-page/threads/MessageBox.tsx#write", '"your message"'],
  ["features/issue-page/useIssueBlockedBy.ts#write", "`what ${issueKey} waits on`"],
  ["features/issue-page/useIssueHeaderWrites.ts#releaseClaim", '"the release of this claim"'],
  [
    "features/issue-page/useIssueHeaderWrites.ts#updateIssue",
    '({ input }) => input.parent === undefined ? "this change to the issue" : "the new parent"',
  ],
  ["features/issue-page/useIssueHeaderWrites.ts#statusWrite", fallback],
  ["features/issue-page/useIssueHeaderWrites.ts#labels", fallback],
  ["features/issue-page/useIssueHeaderWrites.ts#pin", '"the pin status"'],
  ["features/issue-page/useIssueSubscribers.ts#unsubscribe", fallback],
  ["features/issue/CreateIssueDialog.tsx#mutation", '"the new issue"'],
  ["features/issue/IssueHeader.tsx#unsubscribe", `"this agent's unsubscribe"`],
  ["features/issue/IssueHeader.tsx#releaseClaim", '"the release of this claim"'],
  [
    "features/issue/IssueHeader.tsx#updateIssue",
    '(input) => (input.parent === undefined ? "this change to the issue" : "the new parent")',
  ],
  ["features/issue/IssueHeader.tsx#labelsMutation", fallback],
  ["features/issue/IssueHeader.tsx#updateState", '"the pin status"'],
  ["features/issue/parent-status/useParentStatusMove.ts#change", '"this status change"'],
  ["features/issue/pin-write.ts#writePin", fallback],
  ["features/issue/useIssueComponents.ts#mutation", "`the components of ${issue.key}`"],
  [
    "features/issue/useIssueFieldWrite.ts#press",
    "`the ${FIELD_WORDS[pick.field]} of ${pick.issueKey}`",
  ],
  ["features/margin/useCommentActionQueue.ts#action", '"this action"'],
  ["features/priorities/IssuePriorityLine.tsx#write", '"what this issue advances"'],
  ["features/priorities/priority-writes.ts#add", fallback],
  ["features/priorities/priority-writes.ts#heldId", fallback],
  ["features/priorities/priority-writes.ts#patch", fallback],
  ["features/priorities/priority-writes.ts#text", fallback],
  ["features/project/board-moves.ts#patch", boardMoveWhat],
  ["features/project/board-moves.ts#placed", boardMoveWhat],
  ["features/project/issues-table-actions.ts#answer", "what"],
  ["features/project/issues-table-actions.ts#creation", "`the epic “${title}”`"],
  ["features/search/offer.ts#press", "what"],
  ["features/settings/AgentTokensSection.tsx#createToken", '"the new agent token"'],
  ["features/settings/AgentTokensSection.tsx#revokeToken", fallback],
  ["features/settings/AgentTokensSection.tsx#setTokenScopes", fallback],
  ["features/settings/ArchitectureSourcesSection.tsx#saveSource", '"the architecture source"'],
  [
    "features/settings/ArchitectureSourcesSection.tsx#deleteSource",
    "(source) => `the removal of ${sourceName(source)}`",
  ],
  [
    "features/settings/ArchitectureSourcesSection.tsx#refreshSource",
    "(source) => `the refresh of ${sourceName(source)}`",
  ],
  [
    "features/settings/LegionDaemonsSection.tsx#saveDaemon",
    "({ project }) => `the Legion daemon of ${project}`",
  ],
  [
    "features/settings/LegionDaemonsSection.tsx#removeDaemon",
    "(named) => `the removal of ${named}'s Legion daemon`",
  ],
  ["features/settings/GitHubAccountSection.tsx#disconnect", '"the GitHub disconnect"'],
  ["features/settings/ProjectsSection.tsx#createProject", '"the new project"'],
  ["features/settings/ProjectsSection.tsx#mutation", "what"],
  [
    "features/writes/useKeyedWrite.ts#request",
    'typeof what === "function" ? what(variables) : what',
  ],
  ["features/writes/useKeyedWrite.ts#write", 'typeof what === "function" ? what(variables) : what'],
  ["features/writes/useSendMarkOnce.ts#useSendMarkOnce", fallback],
]);

// Every other .run call must be accounted for, so a new Writes receiver cannot slip past the test.
const otherRuns: Readonly<Record<string, true>> = {
  "components/SelectionBar.tsx#overflowAction": true,
  "components/SplitButton.tsx#item": true,
  "features/agent-view/AgentConversationPage.tsx#sessionSwitch": true,
  "features/delivery/SessionGroupsEditor.tsx#change": true,
  "features/issue-page/IssueActionsMenu.tsx#action": true,
  "features/project/issues-table-actions.ts#waiting": true,
  "features/shell/keymap.ts#binding": true,
  "features/shell/keymap.ts#resolution.exact.binding": true,
  "features/shell/keymap.ts#latest.current[index]": true,
};

function ownerOf(node: ts.Node): string | undefined {
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    if (ts.isFunctionDeclaration(parent) || ts.isMethodDeclaration(parent)) {
      return parent.name?.getText();
    }
  }
  return undefined;
}

/** The local function an unbound call is made in, such as one of a component's two sends. */
function helperOf(node: ts.Node): string | undefined {
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    if (ts.isFunctionDeclaration(parent) || ts.isMethodDeclaration(parent)) return undefined;
    if (
      (ts.isArrowFunction(parent) || ts.isFunctionExpression(parent)) &&
      ts.isVariableDeclaration(parent.parent)
    ) {
      return text(parent.parent.name);
    }
  }
  return undefined;
}

function bindingOf(call: ts.CallExpression): string | undefined {
  // A chained .then/.catch or an await still belongs to the call's assigned result.
  let node: ts.Node = call;
  for (;;) {
    const parent = node.parent;
    if (ts.isVariableDeclaration(parent)) return text(parent.name);
    if (ts.isConditionalExpression(parent)) {
      if (node === parent.whenTrue) return "request";
      if (node === parent.whenFalse) return "write";
    }
    // An assignment in one arm of an `if` is named by its arm, as a conditional's arms are.
    if (
      ts.isBinaryExpression(parent) &&
      parent.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      parent.right === node
    ) {
      const arm = parent.parent.parent;
      const branch = arm.parent;
      if (ts.isExpressionStatement(parent.parent) && ts.isBlock(arm) && ts.isIfStatement(branch)) {
        if (arm === branch.thenStatement) return "request";
        if (arm === branch.elseStatement) return "write";
      }
    }
    if (
      (ts.isPropertyAccessExpression(parent) || ts.isCallExpression(parent)) &&
      parent.expression === node
    ) {
      node = parent;
    } else if (ts.isAwaitExpression(parent) || ts.isParenthesizedExpression(parent)) {
      node = parent;
    } else {
      return undefined;
    }
  }
}

/** Finds a preceding local variable holding shared options, such as the board's two writes. */
function initializerOf(identifier: ts.Identifier): ts.Expression | undefined {
  for (let parent = identifier.parent; parent !== undefined; parent = parent.parent) {
    if (!ts.isBlock(parent)) continue;
    for (const statement of parent.statements) {
      if (statement.pos >= identifier.pos) break;
      if (!ts.isVariableStatement(statement)) continue;
      for (const declaration of statement.declarationList.declarations) {
        if (ts.isIdentifier(declaration.name) && declaration.name.text === identifier.text) {
          return declaration.initializer;
        }
      }
    }
  }
  return undefined;
}

function whatOf(options: ts.Expression | undefined): ts.Expression | undefined {
  if (options === undefined) return undefined;
  if (ts.isIdentifier(options)) {
    const initializer = initializerOf(options);
    // A wrapper taking an options parameter has to account for forwarding that parameter.
    return initializer === undefined ? options : whatOf(initializer);
  }
  if (ts.isCallExpression(options) && ts.isIdentifier(options.expression)) {
    const name = options.expression.text;
    const helper = options
      .getSourceFile()
      .statements.find(
        (statement): statement is ts.FunctionDeclaration =>
          ts.isFunctionDeclaration(statement) && statement.name?.text === name
      );
    const returned = helper?.body?.statements.find(ts.isReturnStatement);
    return whatOf(returned?.expression);
  }
  if (ts.isAsExpression(options)) return whatOf(options.expression);
  if (ts.isConditionalExpression(options)) {
    // Either arm may be passed, so the call forwards words only where both arms forward the same.
    const whenTrue = whatOf(options.whenTrue);
    const whenFalse = whatOf(options.whenFalse);
    return whenTrue !== undefined && whenFalse !== undefined && text(whenTrue) === text(whenFalse)
      ? whenTrue
      : undefined;
  }
  if (!ts.isObjectLiteralExpression(options)) return undefined;
  // Later options win over earlier spreads.
  for (let i = options.properties.length - 1; i >= 0; i--) {
    const prop = options.properties[i];
    if (prop === undefined) continue;
    if (ts.isSpreadAssignment(prop)) {
      const value = whatOf(prop.expression);
      if (value !== undefined) return value;
    } else if (
      (ts.isIdentifier(prop.name) || ts.isStringLiteral(prop.name)) &&
      prop.name.text === "what"
    ) {
      if (ts.isPropertyAssignment(prop)) return prop.initializer;
      if (ts.isShorthandPropertyAssignment(prop)) return initializerOf(prop.name) ?? prop.name;
    }
  }
  return undefined;
}

test("every write of the app names the words of its own surface", () => {
  const { mods } = readProgram(resolve(import.meta.dir, ".."));
  const unseen = new Map(expected);
  const problems: string[] = [];
  let count = 0;

  for (const { rel, sf } of mods.values()) {
    const visit = (node: ts.Node): void => {
      if (ts.isCallExpression(node)) {
        const name = calleeName(node);
        const optionsIndex =
          name === "useOutstandingAnswerWrite" || name === "useInboxAnswerWrite"
            ? 2
            : name === "useAskWrites"
              ? 1
              : name === "useDeliveryAgain"
                ? 4
                : 0;
        let write =
          name === "useKeyedWrite" ||
          name === "useOutstandingAnswerWrite" ||
          name === "useInboxAnswerWrite" ||
          name === "useOwnAnswerWrite" ||
          name === "useAskWrites" ||
          name === "useDeliveryAgain";
        if (name === "claimUnsent" && ts.isPropertyAccessExpression(node.expression)) write = true;
        if (name === "run" && ts.isPropertyAccessExpression(node.expression)) {
          const receiver = text(node.expression.expression);
          write =
            receiver === "writes" ||
            receiver === "this.#writes" ||
            calleeName(node.expression.expression) === "writesOf";
          if (!write && !otherRuns[`${rel}#${receiver}`]) {
            problems.push(`${where(node)}: UNKNOWN .run receiver ${receiver}`);
          }
        }
        if (write) {
          count++;
          const owner = ownerOf(node);
          const binding = bindingOf(node);
          const qualified = `${rel}#${owner}.${binding ?? helperOf(node)}`;
          const key = expected.has(qualified) ? qualified : `${rel}#${binding ?? owner}`;
          const wanted = unseen.get(key);
          const what = whatOf(node.arguments[optionsIndex]);
          const actual = what === undefined ? null : text(what);
          if (wanted === undefined) {
            problems.push(`${where(node)}: no table entry for ${key} (or the call is duplicated)`);
          } else if (actual !== wanted) {
            problems.push(
              `${where(node)} (${key}): expected ${wanted ?? "no what"}; got ${actual ?? "no what"}`
            );
          }
          unseen.delete(key);
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }

  console.log(`Write what census: ${count} calls`);
  if (count === 0) problems.push("UNKNOWN: no write calls found");
  for (const key of unseen.keys()) problems.push(`No write call for table entry ${key}`);
  expect(problems).toEqual([]);
});
