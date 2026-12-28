import { createHash } from "node:crypto";
import type { ProductionRoute } from "./production-route";

export const fixtureRoute = {
  origin: "https://production.example",
  kube: {
    host: "fixture-read-box",
    identity: "fixture-kube-reader@example.invalid",
    context: "fixture-production",
    namespace: "dispatch",
    deployment: "dispatch",
    selector: "app=dispatch",
    container: "envoy-dispatch",
  },
  controller: {
    role: "legion-example-controller",
    podAccount: "fixture-controller-worker",
  },
  database: {
    host: "guide-db.example",
    port: 5432,
    name: "dispatch",
    login: "fixture-db-reader@example.invalid",
  },
} satisfies ProductionRoute;

export const fixtureRouteBytes = `${JSON.stringify({ version: 1, ...fixtureRoute })}\n`;
export const fixtureRouteSha256 = createHash("sha256").update(fixtureRouteBytes).digest("hex");
