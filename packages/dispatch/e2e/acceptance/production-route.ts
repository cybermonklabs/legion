import { isAbsolute } from "node:path";
import { readOrigin, readPrivateFile } from "./production-read-evidence";
import { digest, record, requireEvidence } from "./production-read-receipt";
import { productionRouteSha256 } from "./production-route-pin";

export interface ProductionRoute {
  origin: string;
  kube: {
    host: string;
    identity: string;
    context: string;
    namespace: string;
    deployment: string;
    selector: string;
    container: string;
  };
  controller: { role: string; podAccount: string };
  database: { host: string; port: number; name: string; login: string };
}

const overrides = [
  "DISPATCH_CHECK_KUBE_CONTEXT",
  "DISPATCH_CHECK_KUBE_NAMESPACE",
  "DISPATCH_CHECK_KUBE_DEPLOYMENT",
  "DISPATCH_CHECK_KUBE_SELECTOR",
  "DISPATCH_CHECK_KUBE_CONTAINER",
  "DISPATCH_CHECK_READ_CONTROLLER",
  "DISPATCH_CHECK_READ_ORIGIN",
  "DISPATCH_CHECK_COORDINATION_URL",
  "DISPATCH_CHECK_DATABASE_URL",
] as const;
const host = /^[a-zA-Z0-9][a-zA-Z0-9.-]*$/u;
const name = /^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/u;
const user = /^[a-zA-Z0-9_.-]+@[a-zA-Z0-9.-]+$/u;
const selector = /^[a-zA-Z0-9_./-]+=[a-zA-Z0-9_.-]+$/u;

export async function productionRouteIn(env: NodeJS.ProcessEnv): Promise<ProductionRoute> {
  for (const key of overrides) {
    requireEvidence(env[key] === undefined, `${key} cannot override the approved production route`);
  }
  const path = env.DISPATCH_CHECK_PRODUCTION_ROUTE_FILE;
  requireEvidence(
    path && isAbsolute(path),
    "Set DISPATCH_CHECK_PRODUCTION_ROUTE_FILE to the absolute path of the approved private profile"
  );
  const bytes = await readPrivateFile(path, 4096);
  requireEvidence(
    digest(bytes) === productionRouteSha256,
    "The production route file does not match the approved profile"
  );
  const value: unknown = JSON.parse(bytes.toString("utf8"));
  requireEvidence(
    record(value) && value.version === 1,
    "The approved production route profile has an unsupported format"
  );
  const { kube, controller, database } = value;
  requireEvidence(
    record(kube) && record(controller) && record(database),
    "The production route profile is incomplete"
  );
  function field(entry: Record<string, unknown>, key: string, pattern: RegExp) {
    const val = entry[key];
    requireEvidence(
      typeof val === "string" && pattern.test(val),
      `Invalid production route field: ${key}`
    );
    return val;
  }
  const { port } = database;
  requireEvidence(
    typeof port === "number" && Number.isInteger(port) && port > 0 && port <= 65535,
    "Invalid production route field: port"
  );
  return {
    origin: readOrigin(value.origin, "deployment"),
    kube: {
      host: field(kube, "host", host),
      identity: field(kube, "identity", user),
      context: field(kube, "context", name),
      namespace: field(kube, "namespace", name),
      deployment: field(kube, "deployment", name),
      selector: field(kube, "selector", selector),
      container: field(kube, "container", name),
    },
    controller: {
      role: field(controller, "role", name),
      podAccount: field(controller, "podAccount", name),
    },
    database: {
      host: field(database, "host", host),
      port,
      name: field(database, "name", name),
      login: field(database, "login", user),
    },
  };
}
