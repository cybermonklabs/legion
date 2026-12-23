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
    handle() {
      const store = localDiscovery();
      try {
        return Response.json({ candidates: store.list(), lastRun: store.lastRun() });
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
