import {
  hashKey,
  partialMatchKey,
  type Query,
  type QueryCache,
  type QueryKey,
} from "@tanstack/react-query";

const INBOX_NUMBER: QueryKey = ["me-inbox"];

const INBOX_READS: readonly QueryKey[] = [
  ["inbox"],
  ["me", "replies", "inbox", "inbox"],
  INBOX_NUMBER,
];

export function isInboxNumber({ queryKey }: Query): boolean {
  return partialMatchKey(queryKey, INBOX_NUMBER);
}

export function inboxReadsBeside(cache: QueryCache, query: Query): readonly Query[] {
  if (!INBOX_READS.some((read) => partialMatchKey(query.queryKey, read))) return [];
  return INBOX_READS.flatMap((queryKey) => cache.findAll({ queryKey })).filter(
    (read) => read !== query
  );
}

function idOf(query: Query): unknown {
  const { data } = query.state;
  return typeof data === "object" && data !== null && "id" in data ? data.id : undefined;
}

function issueOf(query: Query): unknown {
  const { data } = query.state;
  return typeof data === "object" && data !== null && "issue_key" in data
    ? data.issue_key
    : undefined;
}

function otherKeyOf(query: Query): QueryKey | undefined {
  const [kind, first, form, ...more] = query.queryKey;
  switch (kind) {
    case "ask":
      return ["ask-thread", first];
    case "ask-thread":
      return ["ask", first];
    case "decisions":
      return form === undefined ? [kind, first, "spec-marks"] : [kind, first];
    case "issue":
      if (form === undefined) return [kind, first, "full"];
      return form === "full" && more.length === 0 ? [kind, first] : undefined;
    case "issues":
      if (first !== "advances") return undefined;
      return more.length > 0 && query.queryKey.at(-1) === "pages"
        ? query.queryKey.slice(0, -1)
        : [...query.queryKey, "pages"];
    case "priorities": {
      const projects = query.queryKey.slice(2);
      if (first === "full") return [kind, "summary", ...projects];
      return first === "summary" ? [kind, "full", ...projects] : undefined;
    }
    default:
      return undefined;
  }
}

const DOCUMENT_ADDRESSES: readonly QueryKey[] = [["artifact-ref"], ["artifacts"]];

function documentReadsBeside(cache: QueryCache, query: Query): readonly Query[] {
  const byId = query.queryKey[0] === "artifact";
  const id = byId ? query.queryKey[1] : idOf(query);
  const copies = [
    ["artifact", id],
    ["artifact", id, "row"],
  ].map(hashKey);
  const others = copies.flatMap((copy) =>
    copy === query.queryHash ? [] : (cache.get(copy) ?? [])
  );
  if (!byId) return others;
  if (!copies.includes(query.queryHash)) return [];
  const addresses = DOCUMENT_ADDRESSES.flatMap((queryKey) => cache.findAll({ queryKey }));
  return [...others, ...addresses.filter((address) => idOf(address) === id)];
}

export function otherReadsOf(cache: QueryCache, query: Query): readonly Query[] {
  const { queryKey } = query;
  if (queryKey[0] === "artifact" || DOCUMENT_ADDRESSES.some(([kind]) => kind === queryKey[0])) {
    return documentReadsBeside(cache, query);
  }
  if (queryKey[0] === "members") {
    return cache.findAll({ predicate: (page) => page !== query, queryKey: ["members"] });
  }
  if (queryKey[0] === "handoffs") {
    return cache.findAll({
      predicate: (handoff) => issueOf(handoff) === queryKey[1],
      queryKey: ["handoff"],
    });
  }
  const inbox = inboxReadsBeside(cache, query);
  if (inbox.length > 0) return inbox;
  const key = otherKeyOf(query);
  const other = key === undefined ? undefined : cache.get(hashKey(key));
  return other === undefined ? [] : [other];
}
