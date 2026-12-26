import type { CDPSession } from "@playwright/test";

export interface ChromeStackTraceId {
  readonly id: string;
  readonly debuggerId?: string;
}

export interface ChromeCallFrame {
  readonly scriptId: string;
  readonly functionName: string;
  readonly url: string;
  readonly lineNumber: number;
  readonly columnNumber: number;
}

export interface ChromeStackTrace {
  readonly description?: string;
  readonly callFrames: readonly ChromeCallFrame[];
  readonly parent?: ChromeStackTrace;
  readonly parentId?: ChromeStackTraceId;
}

export interface NativeInitiatorAncestry {
  readonly complete: boolean;
  readonly problem: string | null;
  readonly segments: readonly {
    readonly via: "initiator" | "parent" | "parentId";
    readonly parentId: ChromeStackTraceId | null;
    readonly description: string | null;
    readonly callFrames: readonly ChromeCallFrame[];
  }[];
}

export const NATIVE_STACK_LIMITS = { maxDepth: 32, maxFrames: 200 } as const;

export async function enableNativeInitiatorStacks(session: CDPSession): Promise<void> {
  try {
    await session.send("Runtime.enable");
    await session.send("Debugger.enable");
    await session.send("Debugger.setSkipAllPauses", { skip: true });
    await session.send("Runtime.setMaxCallStackSizeToCapture", {
      size: NATIVE_STACK_LIMITS.maxFrames,
    });
    await session.send("Debugger.setAsyncCallStackDepth", {
      maxDepth: NATIVE_STACK_LIMITS.maxDepth,
    });
  } catch (error) {
    throw new Error(`Native initiator capture setup failed: ${String(error)}`);
  }
}

export async function nativeInitiatorStack(
  stack: ChromeStackTrace | undefined,
  lookup: (id: ChromeStackTraceId) => Promise<ChromeStackTrace>
): Promise<NativeInitiatorAncestry> {
  const segments: NativeInitiatorAncestry["segments"][number][] = [];
  const objects = new Set<ChromeStackTrace>();
  const ids = new Set<string>();
  const refuse = (problem: string): NativeInitiatorAncestry => ({
    complete: false,
    problem,
    segments,
  });
  let current = stack;
  let via: NativeInitiatorAncestry["segments"][number]["via"] = "initiator";
  let parentId: ChromeStackTraceId | null = null;
  for (;;) {
    if (current === undefined || current === null || typeof current !== "object")
      return refuse("The native initiator ancestry is missing or incomplete");
    if (objects.has(current))
      return refuse("The native initiator ancestry contains an inline cycle");
    objects.add(current);
    if (segments.length >= NATIVE_STACK_LIMITS.maxDepth)
      return refuse(
        `The native ancestry reaches the capture depth ${NATIVE_STACK_LIMITS.maxDepth}. Its suffix may be incomplete`
      );
    if (
      !Array.isArray(current.callFrames) ||
      (current.description !== undefined && typeof current.description !== "string") ||
      current.callFrames.some(
        (frame) =>
          frame === null ||
          typeof frame !== "object" ||
          typeof frame.scriptId !== "string" ||
          typeof frame.functionName !== "string" ||
          typeof frame.url !== "string" ||
          !Number.isSafeInteger(frame.lineNumber) ||
          !Number.isSafeInteger(frame.columnNumber) ||
          frame.lineNumber < 0 ||
          frame.columnNumber < 0
      )
    )
      return refuse("The native initiator ancestry has an incomplete or invalid stack segment");
    segments.push({
      callFrames: current.callFrames,
      description: current.description ?? null,
      parentId,
      via,
    });
    if (current.callFrames.length >= NATIVE_STACK_LIMITS.maxFrames)
      return refuse(
        `The native segment reaches the frame capture limit ${NATIVE_STACK_LIMITS.maxFrames}. Its frames may be incomplete`
      );
    if (current.parent !== undefined && current.parentId !== undefined)
      return refuse("The native initiator ancestry has both parent and parentId at one segment");
    if (current.parent !== undefined) {
      current = current.parent;
      parentId = null;
      via = "parent";
    } else if (current.parentId !== undefined) {
      const id = current.parentId;
      if (
        id === null ||
        typeof id !== "object" ||
        typeof id.id !== "string" ||
        id.id === "" ||
        (id.debuggerId !== undefined && (typeof id.debuggerId !== "string" || id.debuggerId === ""))
      )
        return refuse("The native initiator ancestry has an incomplete parentId");
      const key = JSON.stringify([id.debuggerId ?? null, id.id]);
      if (ids.has(key))
        return refuse(`The native initiator ancestry contains a parentId cycle at ${key}`);
      ids.add(key);
      try {
        current = await lookup(id);
      } catch (error) {
        return refuse(`Native parentId ${key} lookup failed: ${String(error)}`);
      }
      parentId = id;
      via = "parentId";
    } else {
      if (current.callFrames.length === 0)
        return refuse("The native initiator ancestry ends with an empty, incomplete stack");
      return { complete: true, problem: null, segments };
    }
  }
}
