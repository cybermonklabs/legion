import { afterAll, describe, expect, test } from "bun:test";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { READ_COMMANDS, startAsOfStandIn } from "./as-of-stand-in";

const CUT = "2026-11-10T12:00:00Z";

const standIn = startAsOfStandIn("as-of-acknowledged");

afterAll(() => standIn.stop());

describe("an answer that does not name the cut is refused", () => {
  for (const argv of READ_COMMANDS) {
    test(`dispatch ${argv.join(" ")} --as-of ${CUT}`, async () => {
      const run = await standIn.run([...argv, "--as-of", CUT], { acknowledges: false });
      const output = `${run.stdout}${run.stderr}`;
      const named = run.calls.filter(
        (call) => call.asOf.length > 0 && output.includes(call.text.slice("GET ".length))
      );
      expect({
        code: run.code,
        named: named.length > 0,
        refused: output.includes(`and its answer has no ${DISPATCH_AS_OF_HEADER} header`),
        lines: output.trimEnd().split("\n").length,
      }).toEqual({ code: 1, named: true, refused: true, lines: 1 });
    });
  }
});
