import { expect, test } from "bun:test";
import { dispatchToolSpecs } from "@legion/contracts";
import {
  type DispatchCommand,
  type DispatchToolName,
  dispatchCommands,
} from "../dispatch-commands/table";

const { dispatch_read: _read, ...withoutRead } = dispatchCommands;

// @ts-expect-error - a table that does not hold every command the contract names is refused.
const _missingOneCommand: Record<DispatchToolName, DispatchCommand> = withoutRead;

test("the table holds one handler for every command the contract names", () => {
  expect(Object.keys(dispatchCommands).sort()).toEqual(
    [...dispatchToolSpecs.map((spec) => spec.name)].sort()
  );
});
