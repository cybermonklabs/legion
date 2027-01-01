import { isTreeNodeRoute, parseDispatchReference } from "../refs/routes";
import { NEWER_WORDS_IN_ROW } from "../writes/conflicts";
import type { KeptState, KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";
import { keepEarlierEdit, rowLineKey } from "./kept-lines";
import type { Line } from "./tree-lines";

const EARLIER_LABELS = new Set(["Save the words", "Undo"]);
const POSTED = /^\/api\/(v1\/comments|v2\/asks)\/([^/]+)$/u;
const NOT_SAVED: KeptState = {
  refusal: {
    code: NEWER_WORDS_IN_ROW,
    kind: "api",
    message: "newer words stand in the row",
    status: 409,
  },
  status: "refused",
};

interface EarlierBody {
  readonly body?: string;
  readonly question?: string;
  readonly ops?: readonly {
    readonly op?: string;
    readonly node?: string;
    readonly revision?: string;
    readonly text?: string;
  }[];
}

function earlierEdit({ issue, key, kind, label, request }: KeptWrite): Line | undefined {
  if (kind !== "write" || issue == null || !EARLIER_LABELS.has(label)) return undefined;
  if (request === null || "form" in request) return undefined;
  const { body, ops, question } = (request.body ?? {}) as EarlierBody;
  const place = { after: null, parent: null };
  if (request.method === "PATCH") {
    const [, route, id = ""] = POSTED.exec(request.path) ?? [];
    const text = body ?? question;
    if (route === undefined || text === undefined) return undefined;
    const stored = {
      id: decodeURIComponent(id),
      kind: route === "v1/comments" ? "comment" : "ask",
    } as const;
    return {
      ...place,
      key: rowLineKey(`${stored.kind}/${stored.id}`),
      kind: stored.kind === "comment" ? "post" : "question",
      stored,
      text,
    };
  }
  const [op, ...more] = ops ?? [];
  if (op?.op !== "text" || op.text === undefined || more.length > 0) return undefined;
  const node = parseDispatchReference(op.node ?? "");
  if (!isTreeNodeRoute(node) || op.revision === undefined) return undefined;
  return {
    ...place,
    edit: { key, over: [], request, text: op.text },
    key: rowLineKey(`${node.kind}/${node.id}`),
    kind: node.kind,
    stored: { id: node.id, kind: node.kind, revision: op.revision },
    text: op.text,
  };
}

export const treeTextWrite = defineWriteKind<string>({
  adopts: (kept): KeptWrite | undefined => {
    const edit = earlierEdit(kept);
    if (edit === undefined || kept.issue == null) return undefined;
    if (keepEarlierEdit(kept.login, kept.issue, edit) !== "none") {
      return { ...kept, detail: null, kind: treeTextWrite.name };
    }
    return {
      ...kept,
      detail: edit.text,
      kind: treeTextWrite.name,
      presentation: "indicator",
      state: NOT_SAVED,
    };
  },
  draft: ({ detail }) => detail,
  kept: (detail): detail is string => typeof detail === "string",
  name: "tree-text-of-an-earlier-page",
});
