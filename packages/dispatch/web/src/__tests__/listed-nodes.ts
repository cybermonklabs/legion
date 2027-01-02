import type { Node as ListedNode, NodeList as NodePage } from "@legion/contracts/dispatch-api-v2";
import { http, type RequestHandler } from "msw";

export function listedNode(fields: Partial<ListedNode> & Pick<ListedNode, "address">): ListedNode {
  return {
    author: null,
    created_at: "2026-11-20T00:00:00Z",
    document: null,
    href: "/",
    id: fields.address,
    issue_key: null,
    kind: "comment",
    state: "live",
    title: "",
    ...fields,
  };
}

export function pageOfNodes(items: ListedNode[]): NodePage {
  return { items, next: null, total: items.length };
}

export function citedNodesHandler(
  answerOf: (ref: string) => Partial<ListedNode>,
  refused: () => Promise<Response | undefined> = async () => undefined
): RequestHandler {
  return http.get("/api/v2/nodes", async ({ request }) => {
    const refs = new URL(request.url).searchParams.getAll("ref");
    if (refs.length === 0) return undefined;
    return (
      (await refused()) ??
      Response.json(
        pageOfNodes(refs.map((ref) => listedNode({ address: ref, ref, ...answerOf(ref) })))
      )
    );
  });
}

export function issueDecisionsHandler(items: ListedNode[] = []): RequestHandler {
  return http.get("/api/v2/nodes", ({ request }) =>
    new URL(request.url).searchParams.get("kind") === "decision"
      ? Response.json(pageOfNodes(items))
      : undefined
  );
}
