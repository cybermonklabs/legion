import { z } from "zod";
import { openDiscovery } from "../discovery-store";
import { RequestError, type Route } from "../routes";

function localDiscovery() {
  const path = process.env.ACTIVITY_DISCOVERY_DB;
  if (!path) throw new RequestError(503, "Discovery is not configured on this box.");
  return openDiscovery(path);
}

const decision = z.object({
  id: z.number().int().positive(),
  status: z.enum(["confirmed", "dismissed"]),
});

export const discoveryRoutes: Route[] = [
  {
    method: "GET",
    path: "/api/discovery",
    async handle({ store: source, url, request, tree }) {
      const scope = url.searchParams.get("scope") ?? "all";
      if (scope !== "tree" && scope !== "all")
        throw new RequestError(400, "Choose the current tree or all projects.");
      const keys =
        scope === "tree"
          ? (await tree(source, url.searchParams, request.signal)).nodes.map((node) => node.key)
          : undefined;
      const store = localDiscovery();
      try {
        const latest = store.lastRun(scope);
        const lastRun =
          keys && latest?.issueKeys && !latest.issueKeys.some((key) => keys.includes(key))
            ? null
            : latest;
        return Response.json({ candidates: store.list(keys), lastRun });
      } finally {
        store.close();
      }
    },
  },
  {
    method: "POST",
    path: "/api/discovery/decision",
    async handle({ request }) {
      if (!request.headers.get("content-type")?.startsWith("application/json"))
        throw new RequestError(415, "Send a JSON decision.");
      const { id, status } = decision.parse(await request.json().catch(() => null));
      const store = localDiscovery();
      try {
        if (!store.resolve(id, status))
          throw new RequestError(409, "This candidate is missing or has already been reviewed.");
        return Response.json({ id, status });
      } finally {
        store.close();
      }
    },
  },
];
