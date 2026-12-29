import { type Mock, spyOn } from "bun:test";

const ACT_MESSAGES = [
  { kind: "update outside act", text: "not wrapped in act(" },
  { kind: "unawaited async act", text: "without await" },
  { kind: "overlapping act", text: "overlapping act() calls" },
  { kind: "unawaited suspense", text: "suspended inside an `act` scope" },
  { kind: "act environment off", text: "not configured to support act(" },
] as const;

type ActKind = (typeof ACT_MESSAGES)[number]["kind"];

interface ActRecord {
  readonly component: string | undefined;
  readonly frames: readonly string[];
  readonly kind: ActKind;
}

const records: ActRecord[] = [];

let quiet: Mock<typeof console.error> | undefined;

const STACK_FRAME = /^\s*at (?:(.+?) \()?(.+?):(\d+):\d+\)?$/;

const KEPT_FRAMES = 3;
const WEB_SRC = "/web/src/";
const TEST_FILE = /\.test\.[^/]*$/;
const TEST_HARNESS = `${WEB_SRC}__tests__/`;

const STACK_DEPTH = 100;

export function installActMessageRecorder(): void {
  const print = console.error;
  console.error = (...args: unknown[]) => {
    try {
      recordActMessage(args);
    } finally {
      print.apply(console, args);
    }
  };
}

export function quietConsoleError(): Mock<typeof console.error> {
  restoreQuietConsoleError();
  quiet = spyOn(console, "error").mockImplementation((...args: unknown[]) => {
    recordActMessage(args);
  });
  return quiet;
}

export function restoreQuietConsoleError(): void {
  quiet?.mockRestore();
  quiet = undefined;
}

function recordActMessage(args: readonly unknown[]): void {
  const [text, component] = args;
  if (typeof text !== "string") return;
  const message = ACT_MESSAGES.find((each) => text.includes(each.text));
  if (message === undefined) return;
  records.push({
    component: typeof component === "string" ? component : undefined,
    frames: callerFrames(),
    kind: message.kind,
  });
}

function callerFrames(): string[] {
  const limit = Error.stackTraceLimit;
  Error.stackTraceLimit = STACK_DEPTH;
  const stack = new Error().stack ?? "";
  Error.stackTraceLimit = limit;
  const tests: string[] = [];
  const products: string[] = [];
  for (const line of stack.split("\n")) {
    const frame = STACK_FRAME.exec(line);
    if (frame === null) continue;
    const [, name, path, row] = frame;
    if (path === import.meta.path || !path.includes(WEB_SRC)) continue;
    const place = `${path.slice(path.lastIndexOf(WEB_SRC) + WEB_SRC.length)}:${row}`;
    const caller = name?.replace(/^async /, "");
    const described = caller && caller !== "<anonymous>" ? `${place} (${caller})` : place;
    (TEST_FILE.test(path) || path.includes(TEST_HARNESS) ? tests : products).push(described);
  }
  return [...tests, ...products].slice(0, KEPT_FRAMES);
}

function describeRecord({ component, frames, kind }: ActRecord): string {
  const named = component === undefined ? kind : `${kind} in ${component}`;
  return frames.length === 0 ? named : `${named} at ${frames.join(", ")}`;
}

export function failOnActMessages(where: string): void {
  if (records.length === 0) return;
  const printed = records.splice(0);
  const lines = printed.map((record) => `  ${describeRecord(record)}`);
  const message = `React printed ${printed.length} act message(s) ${where}:\n${lines.join("\n")}`;
  throw new Error(message);
}
