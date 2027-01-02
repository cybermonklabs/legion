import { harnessPorts } from "./harness-ports";

export const plainHttpHost = "dispatch-e2e.test";

export function plainHttpOriginAt(port: number): string {
  return `http://${plainHttpHost}:${port}`;
}

export const plainHttpOrigin = plainHttpOriginAt(harnessPorts().plainHttp.port);

export const httpsTarget = process.env.PLAYWRIGHT_BASE_URL?.startsWith("https:") === true;
export const plainHttpSkipReason = "a deployed https server has no plain-HTTP origin to map";
