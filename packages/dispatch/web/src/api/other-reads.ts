import type {
  Ask,
  AskApprovalDocument,
  AskThreadPage,
  CommentThreadPage,
  MessageThreadPage,
  MyReplyRow,
} from "@legion/contracts";
import {
  hashKey,
  type InfiniteData,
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

export function isInboxRead({ queryKey }: Query): boolean {
  return INBOX_READS.some((read) => partialMatchKey(queryKey, read));
}

export function inboxReadsBeside(cache: QueryCache, query: Query): readonly Query[] {
  if (!isInboxRead(query)) return [];
  return INBOX_READS.flatMap((queryKey) => cache.findAll({ queryKey })).filter(
    (read) => read !== query
  );
}

const ISSUE_THREAD_LISTS = ["asks", "comments", "issue-messages"] as const;

export const issueThreadListKey = (kind: (typeof ISSUE_THREAD_LISTS)[number], issue: string) =>
  [kind, issue, "threads"] as const;

export function issueThreadListMembership({ queryKey, state }: Query) {
  const [, issue] = queryKey;
  if (
    typeof issue !== "string" ||
    !ISSUE_THREAD_LISTS.some((kind) => partialMatchKey(queryKey, issueThreadListKey(kind, issue)))
  ) {
    return undefined;
  }
  const data = state.data as
    | InfiniteData<AskThreadPage | CommentThreadPage | MessageThreadPage>
    | undefined;
  const ids = new Set<string>();
  for (const page of Array.isArray(data?.pages) ? data.pages : []) {
    if (!Array.isArray(page?.threads)) continue;
    for (const row of page.threads) {
      if (row === null || typeof row !== "object") continue;
      const root = "message" in row ? row.message : "comment" in row ? row.comment : row;
      if (typeof root?.id === "string") ids.add(root.id);
      const replies = "replies" in row ? row.replies : "thread" in row ? row.thread?.replies : null;
      if (!Array.isArray(replies)) continue;
      for (const reply of replies) {
        if (typeof reply?.id === "string") ids.add(reply.id);
      }
    }
  }
  return { ids, issue };
}

function artifactId(cache: QueryCache, key: QueryKey): string | undefined {
  const data = cache.get(hashKey(key))?.state.data;
  if (typeof data !== "object" || data === null || !("id" in data)) return undefined;
  return typeof data.id === "string" ? data.id : undefined;
}

function issueReads([, key, form, ...rest]: QueryKey): readonly QueryKey[] {
  if (typeof key !== "string" || (form !== undefined && (form !== "full" || rest.length > 0))) {
    return [];
  }
  return [
    ["issue", key],
    ["issue", key, "full"],
    ["issue-summary", key],
  ];
}

function artifactAddresses([kind, first, slug]: QueryKey): readonly QueryKey[] {
  if (typeof first !== "string") return [];
  if (kind === "doc-summary" && typeof slug === "string") {
    return [
      ["artifact-ref", `${first}/${slug}`],
      [kind, first, slug],
    ];
  }
  if (kind === "artifacts" && typeof slug === "string") return [[kind, first, slug]];
  if (kind !== "artifact-ref") return [];
  const [project, name, ...rest] = first.split("/");
  return project && name && rest.length === 0
    ? [
        [kind, first],
        ["doc-summary", project, name],
      ]
    : [];
}

function knownDocumentAddresses(data: unknown): readonly QueryKey[] {
  if (
    typeof data !== "object" ||
    data === null ||
    !("slug" in data) ||
    typeof data.slug !== "string"
  ) {
    return [];
  }
  if ("session_id" in data && typeof data.session_id === "string") return [];
  if ("issue_key" in data && typeof data.issue_key === "string") {
    return [["artifacts", data.issue_key, data.slug]];
  }
  return "project" in data && typeof data.project === "string"
    ? artifactAddresses(["doc-summary", data.project, data.slug])
    : [];
}

export function approvalDocumentReadKeys(document: AskApprovalDocument): QueryKey[] {
  return [["artifact", document.artifact_id], ...knownDocumentAddresses(document.address)];
}

type ApprovalAskRead = Pick<Ask, "approval">;
type ApprovalHistoryRead = {
  readonly rows?: readonly Pick<MyReplyRow, "approval_documents">[];
};

function approvalDocumentsInHistory(cache: QueryCache): readonly AskApprovalDocument[] {
  return [
    ...cache.findAll({ queryKey: ["me", "answers"] }),
    ...cache.findAll({ queryKey: ["me", "replies"] }),
  ].flatMap(({ state }) => {
    const history = state.data as
      | ApprovalHistoryRead
      | InfiniteData<ApprovalHistoryRead>
      | undefined;
    if (history === undefined) return [];
    const pages = "pages" in history ? history.pages : [history];
    return pages.flatMap(({ rows }) => rows?.flatMap((row) => row.approval_documents ?? []) ?? []);
  });
}

function approvalIdAtAddress(
  cache: QueryCache,
  addressHashes: ReadonlySet<string>
): string | undefined {
  const inbox = cache
    .findAll({ queryKey: ["inbox"] })
    .flatMap(({ state }) =>
      Array.isArray(state.data) ? (state.data as readonly ApprovalAskRead[]) : []
    );
  const details = ["ask", "ask-thread"].flatMap((kind) =>
    cache
      .findAll({ queryKey: [kind], predicate: ({ queryKey }) => queryKey.length === 2 })
      .map(({ state }) => (state.data as { ask?: ApprovalAskRead } | undefined)?.ask)
  );
  const documents = [
    ...[...inbox, ...details].flatMap((ask) => ask?.approval?.documents ?? []),
    ...approvalDocumentsInHistory(cache),
  ];
  const ids = new Set<string>();
  for (const document of documents) {
    if (knownDocumentAddresses(document.address).some((key) => addressHashes.has(hashKey(key)))) {
      ids.add(document.artifact_id);
    }
  }
  return ids.size === 1 ? [...ids][0] : undefined;
}

function idAtAddress(cache: QueryCache, addresses: readonly QueryKey[]): string | undefined {
  const known = addresses.map((key) => artifactId(cache, key)).find((id) => id !== undefined);
  if (known !== undefined || addresses.length === 0) return known;
  const addressHashes = new Set(addresses.map((key) => hashKey(key)));
  const owners = cache.findAll({
    queryKey: ["artifact"],
    predicate: ({ queryKey, state }) =>
      queryKey.length === 2 &&
      knownDocumentAddresses(state.data).some((key) => addressHashes.has(hashKey(key))),
  });
  const id = owners[0]?.queryKey[1];
  if (owners.length > 0) return owners.length === 1 && typeof id === "string" ? id : undefined;
  return approvalIdAtAddress(cache, addressHashes);
}

function documentReads(cache: QueryCache, query: Query): readonly QueryKey[] {
  const [kind, first] = query.queryKey;
  const addresses = artifactAddresses(query.queryKey);
  const id =
    kind === "artifact" && query.queryKey.length === 2 && typeof first === "string"
      ? first
      : idAtAddress(cache, addresses);
  if (id === undefined) return addresses;
  const byId = ["artifact", id];
  const saved = knownDocumentAddresses(cache.get(hashKey(byId))?.state.data);
  const known = [["artifact-ref"], ["artifacts"], ["doc-summary"]]
    .flatMap((prefix) => cache.findAll({ queryKey: prefix }))
    .filter((candidate) => artifactId(cache, candidate.queryKey) === id)
    .flatMap((candidate) => artifactAddresses(candidate.queryKey));
  return [byId, ...addresses, ...saved, ...known];
}

export function equivalentItemReads(cache: QueryCache, query: Query): readonly QueryKey[] {
  const [kind, id] = query.queryKey;
  if (kind === "issue" || kind === "issue-summary") return issueReads(query.queryKey);
  if ((kind === "ask" || kind === "ask-thread") && typeof id === "string") {
    return [
      ["ask", id],
      ["ask-thread", id],
    ];
  }
  if (
    kind === "artifact" ||
    kind === "artifact-ref" ||
    kind === "artifacts" ||
    kind === "doc-summary"
  ) {
    return documentReads(cache, query);
  }
  return [];
}

function otherPageOf(key: QueryKey): QueryKey | undefined {
  const [kind, first, form, ...more] = key;
  switch (kind) {
    case "decisions":
      return form === undefined ? [kind, first, "spec-marks"] : [kind, first];
    case "issues":
      if (first !== "advances") return undefined;
      return more.length > 0 && key.at(-1) === "pages" ? key.slice(0, -1) : [...key, "pages"];
    case "priorities": {
      const projects = key.slice(2);
      if (first === "full") return [kind, "summary", ...projects];
      return first === "summary" ? [kind, "full", ...projects] : undefined;
    }
    default:
      return undefined;
  }
}

export const membersReadFamily = ["members"] as const;

export const projectVisibilityKey = (project: string | undefined) =>
  ["project", project, "visibility"] as const;

export function projectVisibilityOf([kind, scope, project]: QueryKey): QueryKey | undefined {
  if (kind === "issues" && scope === "board" && typeof project === "string") {
    return projectVisibilityKey(project);
  }
  return kind === "architecture-sources" && typeof scope === "string"
    ? projectVisibilityKey(scope)
    : undefined;
}

export function otherReadsOf(cache: QueryCache, query: Query): readonly QueryKey[] {
  const equivalent = equivalentItemReads(cache, query);
  if (equivalent.length > 0) return equivalent;
  if (query.queryKey[0] === "members") {
    return [
      membersReadFamily,
      ...cache.findAll({ queryKey: membersReadFamily }).map((page) => page.queryKey),
    ];
  }
  const inbox = inboxReadsBeside(cache, query);
  if (inbox.length > 0) return inbox.map((read) => read.queryKey);
  const other = otherPageOf(query.queryKey);
  return other === undefined ? [] : [other];
}
