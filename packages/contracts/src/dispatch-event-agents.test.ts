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

const NOT_JUDGED = [
  ...named(COMMENT_EVENTS, "ask_sessions", "author", "deleted_by", "resolved_by"),
  ...named(MESSAGE_EVENTS, "author", "deleted_by", "deliveries[].requested_by"),
];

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
  const found = new Set<string>();
  const walk = (type: ts.Type, at: string, above: readonly ts.Type[]): void => {
    if (above.includes(type)) return;
    const within = [...above, type];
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
    const kind = checker.getPropertyOfType(type, "kind");
    const kinds = kind === undefined ? undefined : checker.getTypeOfSymbol(kind);
    const literals = kinds === undefined ? [] : kinds.isUnion() ? kinds.types : [kinds];
    if (literals.some((literal) => literal.isStringLiteral() && literal.value === "session")) {
      found.add(at);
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

test("each path of an event to an agent is judged for its reader or left with its reason", () => {
  expect(agentPaths()).toEqual([...JUDGED, ...NOT_JUDGED].sort());
}, 60_000);
