import { jest } from "bun:test";
import { resolve } from "node:path";

const root = resolve(import.meta.dir, "../../../../..");
const modules = "/node_modules/";
const productPath =
  /^packages\/(?:dispatch\/web\/src|proof-editor\/src|contracts\/src|envoy-client\/src)\//;
const collectedTestFile = /[._](?:test|spec)\.(?:ts|tsx|js|jsx|mjs|cjs|mts|cts)$/i;
const ROW_GUARD_MS = 60_000;

type Decision = { kind: string; site?: string };

export function decide(stack: string | undefined): Decision {
  if (stack === undefined) return { kind: "no stack" };
  for (const raw of stack.split("\n").slice(1)) {
    const frame = raw.replace("<root>", root);
    const location = /(?:\(|\s)(\/[^()]+):(\d+):\d+\)?\s*$/.exec(frame);
    if (!location || raw.includes("<preload>") || location[1] === import.meta.path) continue;
    const [, file, line] = location;
    if (
      file.endsWith("/happy-dom/lib/window/BrowserWindow.js") &&
      /^\s*at (setTimeout|setInterval) /.test(raw)
    ) {
      continue;
    }
    if (file.includes(modules)) {
      const modulePath = file.slice(file.lastIndexOf(modules) + modules.length);
      return { kind: `library ${modulePath.split("/", 2).join("/")}` };
    }
    const relative = file.slice(root.length + 1);
    if (!file.startsWith(`${root}/`) || !productPath.test(relative))
      return { kind: `outside ${file}` };
    if (
      collectedTestFile.test(relative) ||
      /\.test\.|\/__tests__\/|\/tests\/|fixture/.test(relative)
    ) {
      return { kind: "test" };
    }
    return { kind: "product", site: `${relative.replace(/^packages\/dispatch\//, "")}:${line}` };
  }
  return { kind: "no frame" };
}

const realClockArms: string[] = [];

export function failOnRealClockProductTimers(where: string): void {
  if (realClockArms.length === 0) return;
  const sites = realClockArms.join("\n");
  realClockArms.length = 0;
  throw new Error(
    `Product timers armed on the real clock: ${where}\n${sites}\n` +
      "Hold a fake clock, or set the period to 60 000 ms or more."
  );
}

function install(): void {
  function wrap<T extends typeof setTimeout | typeof setInterval>(real: T): T {
    return new Proxy(real, {
      apply(target, receiver, args: unknown[]) {
        if (typeof args[0] === "function" && !jest.isFakeTimers()) {
          const delay = Number(args[1] ?? 0);
          if (delay > 0 && delay < ROW_GUARD_MS) {
            const decision = decide(new Error().stack);
            if (decision.kind === "product") realClockArms.push(`${decision.site} (${delay} ms)`);
          }
        }
        return Reflect.apply(target, receiver, args);
      },
    });
  }

  globalThis.setTimeout = wrap(globalThis.setTimeout);
  globalThis.setInterval = wrap(globalThis.setInterval);
}

if (collectedTestFile.test(Bun.main)) install();
