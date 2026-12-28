import {
  canonicalTopic,
  DISPATCH_DASHBOARD_PAGES,
  dispatchDocumentSubject,
  legacyDispatchIssueSubject,
  type OpenAskOwner,
  parseBlockFragment,
  SESSION_ID_PATTERN,
} from "@legion/contracts";

const issueViewReferences = DISPATCH_DASHBOARD_PAGES.tabs
  .map(({ reference }) => reference)
  .filter((reference) => !["log", "activity", "children"].includes(reference));

const issueReferencePattern = new RegExp(
  `^dispatch://([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?:/(spec)|/(log|activity)|/(children)|/(comments)|/(${issueViewReferences.join("|")})|/artifact/([^/@]+)(?:@v(\\d+))?|/ask/([^/]+)|/comment/([^/]+)|/message/([^/]+))?$`
);

export interface OwnerTopic {
  readonly label: string;
  readonly topic: string;
}

export function documentLabel(project: string, slug: string): string {
  return `${project}/${slug}`;
}

export function ownerTitle(owner: OpenAskOwner): string {
  const { issue, document } = owner;
  if (issue !== undefined) return `${issue.key}: ${issue.title}`;
  if (document !== undefined) return `${document.project} / ${document.name}`;
  return "";
}

export function issueTopic(key: string): OwnerTopic {
  return { label: key, topic: canonicalTopic(legacyDispatchIssueSubject(key, ">")).canonical };
}

export function documentTopicOf(project: string, slug: string): OwnerTopic {
  return {
    label: documentLabel(project, slug),
    topic: dispatchDocumentSubject(project, slug, ">"),
  };
}

export function dispatchIssueRef(key: string): string {
  return `dispatch://${key}`;
}

export function dispatchDocumentRef(owner: string, slug: string): string {
  return `dispatch://${owner}/artifact/${slug}`;
}

export const ITEM_KINDS = ["ask", "comment", "message"] as const;

export type ItemKind = (typeof ITEM_KINDS)[number];

export function dispatchChildRef(ownerRef: string, kind: ItemKind, id: string): string {
  return `${ownerRef}/${kind}/${id}`;
}

export type AgentItemRef =
  | { readonly session: string; readonly kind: "ask" | "comment" | "message"; readonly id: string }
  | { readonly role: string; readonly kind: "message"; readonly id: string };

const agentItemReferencePattern = new RegExp(
  `^dispatch://agent/(${SESSION_ID_PATTERN})/(ask|comment|message)/([^/#]+)$`,
  "u"
);
const roleMessageReferencePattern = /^dispatch:\/\/role\/([a-z0-9-]+)\/message\/([^/#]+)$/u;

export function parseAgentItemRef(ref: string): AgentItemRef | null {
  const [, role, roleMessage] = ref.match(roleMessageReferencePattern) ?? [];
  if (role !== undefined && roleMessage !== undefined) {
    return { role, kind: "message", id: roleMessage };
  }
  const [, session, kind, id] = ref.match(agentItemReferencePattern) ?? [];
  return session === undefined ||
    (kind !== "ask" && kind !== "comment" && kind !== "message") ||
    id === undefined
    ? null
    : { session, kind, id };
}

export function dispatchAgentItemRef(item: AgentItemRef): string {
  return "role" in item
    ? `dispatch://role/${item.role}/message/${item.id}`
    : `dispatch://agent/${item.session}/${item.kind}/${item.id}`;
}

export type Owner =
  | { readonly kind: "issue"; readonly issue: string }
  | {
      readonly kind: "project";
      readonly project: string;
    };

export interface ParsedDispatchRef {
  readonly owner: Owner;
  readonly kind:
    | "issue"
    | "spec"
    | "log"
    | "children"
    | "comments"
    | "tab"
    | "artifact"
    | "block"
    | "ask"
    | "comment"
    | "message";
  readonly id: string;
  readonly version?: number;
  readonly artifact?: string;
  readonly block?: string;
  readonly document?: string;
  readonly item?: { readonly kind: ItemKind; readonly id: string };
  readonly pin?: string;
}

function parseBlockRef(holder: string, fragment: string): ParsedDispatchRef | null {
  const target = holder.includes("@") ? undefined : parseBlockFragment(fragment);
  const parsed = parseDispatchRef(holder);
  if (target === undefined || parsed === null) {
    return null;
  }
  const pin = target.pin === undefined ? {} : { pin: target.pin };
  const artifact = parsed.artifact === undefined ? {} : { artifact: parsed.artifact };
  if (
    parsed.kind === "ask" ||
    parsed.kind === "comment" ||
    (parsed.kind === "message" && target.pin === undefined)
  ) {
    return {
      owner: parsed.owner,
      kind: "block",
      id: parsed.id,
      block: target.block,
      item: { kind: parsed.kind, id: parsed.id },
      ...artifact,
      ...pin,
    };
  }
  if (parsed.kind !== "spec" && parsed.kind !== "artifact") {
    return null;
  }
  return {
    owner: parsed.owner,
    kind: "block",
    id: parsed.id,
    block: target.block,
    document: holder,
    ...(parsed.owner.kind === "project" ? { artifact: parsed.id } : {}),
    ...pin,
  };
}

export function parseDispatchRef(ref: string): ParsedDispatchRef | null {
  const hash = ref.indexOf("#");
  if (hash !== -1 && ref.startsWith("b-", hash + 1)) {
    return parseBlockRef(ref.slice(0, hash), ref.slice(hash + 3));
  }
  const projectDocument = ref.match(
    /^dispatch:\/\/([A-Z][A-Z0-9]{1,9})\/artifact\/([^/@]+)(?:@v(\d+))?(?:\/(ask|comment)\/([^/]+))?$/
  );
  if (projectDocument) {
    const [, project, artifact, version, targetKind, targetID] = projectDocument;
    if (
      project === undefined ||
      artifact === undefined ||
      (version !== undefined && Number(version) < 1)
    ) {
      return null;
    }
    if (targetKind === undefined) {
      return {
        owner: { kind: "project", project },
        kind: "artifact",
        id: artifact,
        ...(version === undefined ? {} : { version: Number(version) }),
      };
    }
    if (version !== undefined) return null;
    if (targetID === undefined || (targetKind !== "ask" && targetKind !== "comment")) return null;
    return {
      owner: { kind: "project", project },
      kind: targetKind,
      id: targetID,
      artifact,
    };
  }

  const issueReference = ref.match(issueReferencePattern);
  if (!issueReference) return null;
  const [, issue, spec, log, children, comments, tab, artifact, version, ask, comment, message] =
    issueReference;
  if (!issue || (version !== undefined && Number(version) < 1)) return null;
  const owner: Owner = { kind: "issue", issue };
  if (spec) return { owner, kind: "spec", id: spec };
  if (log) return { owner, kind: "log", id: log };
  if (children) return { owner, kind: "children", id: children };
  if (comments) return { owner, kind: "comments", id: comments };
  if (tab) return { owner, kind: "tab", id: tab };
  if (artifact) {
    return {
      owner,
      kind: "artifact",
      id: artifact,
      ...(version === undefined ? {} : { version: Number(version) }),
    };
  }
  if (ask) return { owner, kind: "ask", id: ask };
  if (comment) return { owner, kind: "comment", id: comment };
  if (message) return { owner, kind: "message", id: message };
  return { owner, kind: "issue", id: issue };
}
