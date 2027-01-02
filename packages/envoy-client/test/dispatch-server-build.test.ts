import { expect, test } from "bun:test";
import { mkdirSync } from "node:fs";
import * as path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { buildDispatchServer } from "./dispatch-stack";
import type { GoBuild } from "./envoy-stack";

const directory = temporaryDirectory("dispatch-server-build");

test("a candidate checkout builds the server's package of its own tree and names that binary", async () => {
  for (const layout of ["dispatchd", "dispatch"]) {
    const checkout = path.join(directory, layout);
    const bin = path.join(directory, `${layout}-bin`);
    mkdirSync(path.join(checkout, "packages", "envoy", "cmd", layout), { recursive: true });
    const builds: GoBuild[] = [];
    const built = await buildDispatchServer({ bin, checkout }, async (goBuild) => {
      builds.push(goBuild);
    });
    expect(built).toBe(path.join(bin, layout));
    const asked = builds.map(({ bin: out, module, packages }) => ({ out, module, packages }));
    const envoy = path.join(checkout, "packages", "envoy");
    expect(asked).toEqual([{ out: bin, module: envoy, packages: [`./cmd/${layout}`] }]);
  }
});
