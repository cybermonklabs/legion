import { readFileSync } from "node:fs";
import ts from "typescript";

import { memberName, parseSource, visitSource } from "./clock-movers";

interface TimerCall {
  readonly firstLine: number;
  readonly lastLine: number;
  readonly span: number;
  readonly registeredSlot: boolean;
}

const callsByFile = new Map<string, readonly TimerCall[]>();

function timerCalls(path: string): readonly TimerCall[] {
  const cached = callsByFile.get(path);
  if (cached !== undefined) return cached;
  const calls: TimerCall[] = [];
  try {
    const source = parseSource(path, readFileSync(path, "utf8"));
    visitSource(source, (node) => {
      if (!ts.isCallExpression(node)) return;
      const name = memberName(node.expression);
      if (name !== "setTimeout" && name !== "setInterval") return;
      const start = node.getStart(source);
      const end = node.getEnd();
      const delay = node.arguments[1];
      calls.push({
        firstLine: source.getLineAndCharacterOfPosition(start).line,
        lastLine: source.getLineAndCharacterOfPosition(end).line,
        span: end - start,
        registeredSlot:
          delay !== undefined && !(ts.isNumericLiteral(delay) && Number(delay.text) === 0),
      });
    });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  callsByFile.set(path, calls);
  return calls;
}

/** A computed delay of zero still crosses a product timer; a literal zero only queues a task. */
export function hasZeroDelaySlot(path: string, line: number): boolean {
  let smallest: TimerCall | undefined;
  for (const call of timerCalls(path)) {
    if (
      line >= call.firstLine &&
      line <= call.lastLine &&
      (smallest === undefined || call.span < smallest.span)
    ) {
      smallest = call;
    }
  }
  return smallest?.registeredSlot ?? false;
}
