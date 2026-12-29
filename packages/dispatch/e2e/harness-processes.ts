import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

export type DispatchProcess = "a" | "b";

export const dispatchProcesses: readonly DispatchProcess[] = ["a", "b"];

export function isDispatchProcess(value: string): value is DispatchProcess {
  return (dispatchProcesses as readonly string[]).includes(value);
}

export const processPinHeader = "X-Dispatch-E2E-Process";

export const responseAttributionHeader = "X-Dispatch-E2E-Response";

export const processPinCookie = "dispatch-e2e-process";

export const pagePinCookie = "dispatch-e2e-page";
export const apiPinCookie = "dispatch-e2e-api";

const envoyDirectory = fileURLToPath(new URL("../../envoy", import.meta.url));

export const binaryB = process.env.DISPATCH_E2E_BINARY_B
  ? resolve(envoyDirectory, process.env.DISPATCH_E2E_BINARY_B)
  : undefined;

export function webDistOf(target: DispatchProcess): string {
  const treeDist = process.env.DISPATCH_E2E_WEB_DIST || "../dispatch/web/dist";
  if (target === "a") return resolve(envoyDirectory, treeDist);
  if (binaryB !== undefined) return resolve(dirname(binaryB), "web");
  return resolve(envoyDirectory, process.env.DISPATCH_E2E_WEB_DIST_B || treeDist);
}

export function servesThisTree(target: DispatchProcess): boolean {
  return target === "a" || (binaryB === undefined && webDistOf("b") === webDistOf("a"));
}

export function entryChunkOf(dist: string): string {
  const page = join(dist, "index.html");
  return entryChunkIn(readFileSync(page, "utf8"), page);
}

export function entryChunkIn(html: string, source: string): string {
  const entry = /<script type="module" crossorigin src="(\/assets\/[^"]+\.js)"><\/script>/.exec(
    html
  )?.[1];
  if (entry === undefined) throw new Error(`${source} names no entry chunk`);
  return entry;
}

export function chunkHolding(dist: string, source: string): string {
  const maps = join(dist, "source-maps");
  const names = readdirSync(maps).filter((name) => name.endsWith(".js.map"));
  const holders = names.filter((name) => {
    const map = JSON.parse(readFileSync(join(maps, name), "utf8")) as {
      readonly sources?: readonly string[];
    };
    return map.sources?.includes(source) === true;
  });
  const holder = holders.length === 1 ? holders[0] : undefined;
  if (holder === undefined) {
    throw new Error(
      `${holders.length} of the ${names.length} scripts of ${dist} hold ${source}, where one ` +
        `must: ${holders.join(", ")}`
    );
  }
  return `/assets/${holder.slice(0, -".map".length)}`;
}

export function pinnedTo(target: DispatchProcess): Record<string, string> {
  return { [processPinHeader]: target };
}

function resolveProcessCount(): 1 | 2 {
  const requested = process.env.DISPATCH_E2E_PROCESSES;
  if (requested === undefined || requested === "" || requested === "1") return 1;
  if (requested === "2") return 2;
  throw new Error(
    `DISPATCH_E2E_PROCESSES must be "1", "2" or unset, not ${JSON.stringify(requested)}. ` +
      "Leave it unset (or 1) to run one Dispatch server, or set it to 2 to run two behind the " +
      "round-robin proxy, as `bun run e2e:multiprocess` does."
  );
}

export const harnessProcessCount = resolveProcessCount();

<<<<<<< 7e88b86073e3345cd42889689480e4c545a67dc1
/** False where acceptance/release-smoke.sh runs a release's production build, which has no hook. */
=======
>>>>>>> d13d4984341f11b79e952beb5146c1363e478625
export const serversHaveTestHooks = process.env.DISPATCH_E2E_NO_TEST_HOOKS !== "1";
