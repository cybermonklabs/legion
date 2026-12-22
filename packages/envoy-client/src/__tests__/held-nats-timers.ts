import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { placeArming } from "@legion/test-fixtures/timer-record";

/** The root of nats.js's core, which arms its handshake, reconnect and ping timers, as the frames
 *  of its stacks name it. */
export const NATS_CORE_ROOT = dirname(
  Bun.resolveSync("@nats-io/nats-core/package.json", import.meta.dir)
);

/** The roots of nats.js's own code, its core and its Node transport, as the frames of its stacks
 *  name them. */
export const NATS_ROOTS: readonly string[] = [
  NATS_CORE_ROOT,
  dirname(Bun.resolveSync("@nats-io/transport-node/package.json", import.meta.dir)),
];

/**
 * Where nats-core's `util.js` (the ES module copy Bun loads) arms the timer of its function `name`,
 * as the timer record names an arming (`file:line`): `timeout`, the timer of a dial's handshake and
 * of its server's name lookup, or `delay`, the sleep of its redial loop between two asks of the
 * redial handler.
 */
export function natsUtilTimer(name: "timeout" | "delay"): string {
  const file = join(NATS_CORE_ROOT, "lib/esm/util.js");
  const lines = readFileSync(file, "utf8").split("\n");
  const start = lines.findIndex((line) => line.startsWith(`export function ${name}(`));
  const at = lines.findIndex(
    (line, index) => start !== -1 && index > start && line.includes("setTimeout(")
  );
  if (at === -1) throw new Error(`no setTimeout of a ${name}() in ${file}`);
  return `${file}:${at + 1}`;
}

/** nats.js's own timers, held (`holdNatsTimers`). */
export interface HeldNatsTimers {
  /** Runs the oldest timer held. */
  runOldest(): void;
  /** Puts the process's `setTimeout` and `clearTimeout` back; a timer still held never runs. */
  release(): void;
}

/**
 * Holds nats.js's own timers until `release`: each timer nats.js's code arms (a handshake's, a
 * reconnect wait, a ping) runs only when the row runs it (`runOldest`), and is dropped when
 * nats.js clears it, so no real time decides what nats.js does: a handshake the row lets a server
 * answer completes before its timer, and a dial the row abandons is still on the address it was
 * on. Every other timer is the process's. A timer is nats.js's by the timer record's own rule
 * (`placeArming`), and a hold set before the record (`recordTimers`) leaves the record reading
 * each arming and each run.
 */
export function holdNatsTimers(): HeldNatsTimers {
  const real = { setTimeout: globalThis.setTimeout, clearTimeout: globalThis.clearTimeout };
  const held = new Map<object, () => void>();
  const ownFrame = (line: string) => line.includes(import.meta.path);
  globalThis.setTimeout = ((handler: TimerHandler, delay?: number, ...args: unknown[]) => {
    const stack = (new Error().stack ?? "").split("\n").filter((line) => !ownFrame(line));
    const place = placeArming(
      stack.join("\n"),
      NATS_ROOTS.map((root) => `${root}/`)
    );
    if (typeof handler !== "function" || typeof place !== "object") {
      return real.setTimeout(handler, delay, ...args);
    }
    const handle = {};
    held.set(handle, () => {
      held.delete(handle);
      handler(...args);
    });
    return handle;
  }) as typeof setTimeout;
  globalThis.clearTimeout = ((handle: Parameters<typeof clearTimeout>[0]) => {
    if (typeof handle !== "object" || handle === null || !held.delete(handle)) {
      real.clearTimeout(handle);
    }
  }) as typeof clearTimeout;
  return {
    runOldest: () => {
      const [oldest] = held.values();
      if (oldest === undefined) throw new Error("nats.js holds no timer to run");
      oldest();
    },
    release: () => {
      globalThis.setTimeout = real.setTimeout;
      globalThis.clearTimeout = real.clearTimeout;
    },
  };
}
