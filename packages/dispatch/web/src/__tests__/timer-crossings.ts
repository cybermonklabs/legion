import { afterEach, jest } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import ts from "typescript";
import { collectedTestFile, memberName, parseSource, visitSource } from "./clock-movers";

const root = resolve(import.meta.dir, "../../../../..");
const dispatch = join(root, "packages/dispatch");
const modules = "/node_modules/";
const productPath =
  /^packages\/(?:dispatch\/web\/src|proof-editor\/src|contracts\/src|envoy-client\/src)\//;
const retrySleep = /\n\s*at sleep \([^)]*@tanstack\/query-core\/build\/modern\/utils\.js:/;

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
    const modulePath = file.slice(file.lastIndexOf(modules) + modules.length);
    if (file.includes(modules)) {
      if (modulePath.startsWith("@tanstack/"))
        return { kind: "tanstack", site: `tanstack:${modulePath}:${line}` };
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

const zeroSlots = new Map<string, boolean>();

function zeroDelaySlot(site: string): boolean {
  const cached = zeroSlots.get(site);
  if (cached !== undefined) return cached;
  const colon = site.lastIndexOf(":");
  const relative = site.slice(0, colon);
  const line = Number(site.slice(colon + 1)) - 1;
  const path = join(relative.startsWith("web/src/") ? dispatch : root, relative);
  let counts = false;
  let smallest = Infinity;
  try {
    const source = parseSource(path, readFileSync(path, "utf8"));
    visitSource(source, (node) => {
      if (!ts.isCallExpression(node)) return;
      const name = memberName(node.expression);
      if (name !== "setTimeout" && name !== "setInterval") return;
      const start = node.getStart(source);
      const end = node.getEnd();
      if (
        end - start >= smallest ||
        source.getLineAndCharacterOfPosition(start).line > line ||
        source.getLineAndCharacterOfPosition(end).line < line
      )
        return;
      smallest = end - start;
      const delay = node.arguments[1];
      counts = delay !== undefined && !(ts.isNumericLiteral(delay) && Number(delay.text) === 0);
    });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  zeroSlots.set(site, counts);
  return counts;
}

export function isCountedTimerArm(
  stack: string | undefined,
  delayMs: number
): Decision & { counted: boolean } {
  const decision = decide(stack);
  const counted =
    decision.kind === "tanstack"
      ? delayMs > 0 || retrySleep.test(stack ?? "")
      : decision.kind === "product" &&
        decision.site !== undefined &&
        (delayMs > 0 || (delayMs === 0 && zeroDelaySlot(decision.site)));
  return { ...decision, counted };
}

function install(): void {
  const fired: string[] = [];
  const dumped = new Set<string>();
  const dumpDir = process.env.DISPATCH_TIMER_STACK_DUMP;
  if (dumpDir) mkdirSync(dumpDir, { recursive: true });

  function wrap<T extends typeof setTimeout | typeof setInterval>(real: T): T {
    return new Proxy(real, {
      apply(target, receiver, args: unknown[]) {
        const handler = args[0];
        if (typeof handler !== "function") return Reflect.apply(target, receiver, args);
        const delay = Number(args[1] ?? 0);
        const stack = new Error().stack;
        const decision = isCountedTimerArm(stack, delay);
        if (dumpDir && stack !== undefined) {
          const key = decision.site ? `${decision.kind} ${decision.site}` : decision.kind;
          if (!dumped.has(key)) {
            dumped.add(key);
            const hash = createHash("sha256").update(key).digest("hex").slice(0, 12);
            const file = join(dumpDir, `${decision.kind.split(" ")[0]}-${hash}.txt`);
            try {
              writeFileSync(file, `${stack}\n`, { flag: "wx" });
            } catch (error) {
              if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
            }
          }
        }
        if (decision.counted) {
          args[0] = function (this: unknown, ...callbackArgs: unknown[]) {
            if (!jest.isFakeTimers()) fired.push(`${decision.site} (${delay} ms)`);
            return Reflect.apply(handler, this, callbackArgs);
          };
        }
        return Reflect.apply(target, receiver, args);
      },
    });
  }

  globalThis.setTimeout = wrap(globalThis.setTimeout);
  globalThis.setInterval = wrap(globalThis.setInterval);
  afterEach(() => {
    if (fired.length === 0) return;
    const sites = fired.join("\n");
    fired.length = 0;
    throw new Error(`Product timers fired on the real clock:\n${sites}`);
  });
}

if (collectedTestFile.test(Bun.main)) install();
