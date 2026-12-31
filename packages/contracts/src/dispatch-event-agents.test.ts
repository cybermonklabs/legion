import { expect, test } from "bun:test";
import path from "node:path";
import ts from "typescript";

const named = (types: readonly string[], ...paths: readonly string[]): string[] =>
  types.flatMap((type) => paths.map((member) => `${type} ${member}`));

const COMMENT_EVENTS = [
  "comment.anchor_refreshed",
  "comment.answered",
  "comment.created",
  "comment.deleted",
  "comment.edited",
  "comment.reopened",
  "comment.resolved",
  "suggestion.accepted",
  "suggestion.rejected",
];

const MESSAGE_EVENTS = ["message.answered", "message.created", "message.deleted", "message.edited"];

const JUDGED = [
  ...named(COMMENT_EVENTS, "deliveries[].session_id", "mentions[].session_id"),
  ...named(MESSAGE_EVENTS, "deliveries[].session_id"),
  ...named(["comment.delivery", "message.accepted", "message.delivery"], "session_id"),
  ...named(["message.withdrawn"], "session_id"),
  ...named(["subscription.remove_requested", "subscription.removed"], "session_id"),
  ...named(["issue.claimed", "issue.released"], "claim.actor", "previous_claim.actor"),
  ...named(["issue.closed", "issue.created", "issue.updated"], "claim.actor"),
];

const ASK_EVENTS = [
  "ask.anchor_refreshed",
  "ask.answered",
  "ask.asked_of",
  "ask.edited",
  "ask.handed_back",
  "ask.opened",
  "ask.resolved",
];

const FOLLOWER_EVENTS = [
  "ask.follower_added",
  "ask.follower_removed",
  "thread.follower_added",
  "thread.follower_removed",
];

const DOCUMENT_EVENTS = [
  "artifact.created",
  "artifact.removed",
  "artifact.renamed",
  "artifact.restored",
];

const AS_STORED: Readonly<Record<string, readonly string[]>> = {
  "who wrote, decided or asked": [
    ...named(["artifact.approved", "artifact.changes_requested"], "actor"),
    ...named(DOCUMENT_EVENTS, "artifact.approval.by", "artifact.approval.requested_by"),
    ...named(DOCUMENT_EVENTS, "artifact.created_by", "artifact.deleted_by"),
    ...named(DOCUMENT_EVENTS, "artifact.versions[].authors[]"),
    ...named(["artifact.version"], "version.authors[]"),
    ...named(ASK_EVENTS, "answer.act.session", "approval.approved.by", "author"),
    ...named(ASK_EVENTS, "last_reply.author", "resolution.actor"),
    ...named(["ask.answered"], "previous_answer.act.session"),
    ...named(["ask.edited"], "edited_by", "rewrite.asked_by"),
    ...named(["block.invalid", "block.repaired"], "disturbed_by"),
    ...named(COMMENT_EVENTS, "author", "deleted_by", "reply_block.deleted_by", "resolved_by"),
    ...named(MESSAGE_EVENTS, "author", "deleted_by", "reply_block.deleted_by"),
    ...named(MESSAGE_EVENTS, "deliveries[].requested_by"),
    ...named(FOLLOWER_EVENTS, "by"),
    ...named(["subscription.remove_requested", "subscription.removed"], "by"),
    ...named(["issue.closed", "issue.created", "issue.updated"], "created_by"),
    ...named(["controller.feed"], "write.actor"),
    ...named(["deploy.written"], "recorded_by.act.session", "recorded_by.origin.session_title"),
    ...named(["document.retired"], "superseded_approval.approved_by"),
    ...named(["node.changed"], "nodes[].author"),
    ...named(["settings.architecture_source.updated"], "source.created_by"),
    ...named(["settings.repo_project.updated"], "mapping.created_by"),
    ...named(["settings.spec_source.updated"], "source.created_by"),
  ],
  "who follows a conversation": [
    ...named(COMMENT_EVENTS, "ask_sessions"),
    ...named(FOLLOWER_EVENTS, "session_id"),
  ],
  "the agent of a conversation's file, which writes no event": named(
    DOCUMENT_EVENTS,
    "artifact.session_id"
  ),
  "who works for a project or on an issue": [
    ...named(["issue.role_holders_changed"], "holders[].session", "previous_holders[].session"),
    ...named(["project.controller_changed"], "previous_session", "session"),
    ...named(["step.recorded"], "session"),
  ],
  "an agent whose event goes only to those who may see it": named(
    ["user_agent_state.updated"],
    "session_id"
  ),
  "a member of the answer to a write, which no event has": named(
    ["project.created", "project.updated"],
    "write_recipients.items[].attempts[].session_id",
    "write_recipients.items[].session_id"
  ),
};

function eventsType(): { readonly checker: ts.TypeChecker; readonly event: ts.Type } {
  const entry = path.join(import.meta.dir, "dispatch-api-events.ts");
  const program = ts.createProgram([entry], {
    target: ts.ScriptTarget.ES2022,
    module: ts.ModuleKind.ESNext,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    strict: true,
    noEmit: true,
    skipLibCheck: true,
  });
  const checker = program.getTypeChecker();
  const source = program.getSourceFile(entry);
  const module = source === undefined ? undefined : checker.getSymbolAtLocation(source);
  const event = (module === undefined ? [] : checker.getExportsOfModule(module)).find(
    (symbol) => symbol.name === "DispatchEvent"
  );
  if (event === undefined) throw new Error("the published formats export no DispatchEvent");
  return { checker, event: checker.getDeclaredTypeOfSymbol(event) };
}

function agentPaths(): string[] {
  const { checker, event } = eventsType();
  const member = (type: ts.Type, name: string): ts.Type => {
    const property = checker.getPropertyOfType(type, name);
    if (property === undefined) throw new Error(`an event has no ${name}`);
    return checker.getTypeOfSymbol(property);
  };
  const isActor = (type: ts.Type): boolean => {
    const kind = checker.getPropertyOfType(checker.getNonNullableType(type), "kind");
    if (kind === undefined) return false;
    const kinds = checker.getTypeOfSymbol(kind);
    return (kinds.isUnion() ? kinds.types : [kinds]).some(
      (literal) => literal.isStringLiteral() && literal.value === "session"
    );
  };
  const found = new Set<string>();
  const walk = (type: ts.Type, at: string, above: readonly ts.Type[]): void => {
    if (above.includes(type)) return;
    const within = [...above, type];
    if (isActor(type)) {
      found.add(at);
      return;
    }
    if (type.isUnion()) {
      for (const part of type.types) walk(part, at, within);
      return;
    }
    if ((type.flags & (ts.TypeFlags.Object | ts.TypeFlags.Intersection)) === 0) return;
    if (checker.isArrayType(type) || checker.isTupleType(type)) {
      for (const item of checker.getTypeArguments(type as ts.TypeReference)) {
        walk(item, `${at}[]`, within);
      }
      return;
    }
    for (const property of checker.getPropertiesOfType(type)) {
      const below = at.endsWith(" ") ? `${at}${property.name}` : `${at}.${property.name}`;
      const value = checker.getNonNullableType(checker.getTypeOfSymbol(property));
      const holds = checker.isArrayType(value)
        ? checker.getTypeArguments(value as ts.TypeReference)[0]
        : value;
      if (/session/.test(property.name) && ((holds?.flags ?? 0) & ts.TypeFlags.String) !== 0) {
        found.add(below);
      }
      walk(checker.getTypeOfSymbol(property), below, within);
    }
    const values = checker.getIndexTypeOfType(type, ts.IndexKind.String);
    if (values !== undefined) walk(values, `${at}{}`, within);
  };
  if (!event.isUnion()) throw new Error("the published events are no union");
  for (const one of event.types) {
    const type = member(one, "type");
    if (!type.isStringLiteral()) throw new Error("an event has no single type");
    walk(member(one, "payload"), `${type.value} `, []);
  }
  return [...found].sort();
}

test("each path of an event to an agent is judged for its reader, or goes out as stored for a known reason", () => {
  expect(agentPaths()).toEqual([...JUDGED, ...Object.values(AS_STORED).flat()].sort());
});
