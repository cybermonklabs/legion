import { describe, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runCapturedCli } from "../../test/kind-at-cut/cli-test";
import {
  loadCapture,
  outputOf,
  READER_CASES,
  type ReaderCase,
  replay,
} from "../../test/kind-at-cut/recordings";
import { bearerCredential } from "../bearer";
import { LEFT_OUT, ReadCut } from "../dispatch-commands/as-of";
import { DispatchClient } from "../dispatch-http";
import { readPictures } from "../dispatch-picture-tools";

const makeDirectory = temporaryDirectories("kind-at-cut-reader");
const producer = loadCapture("producer");
const base = loadCapture("base");

describe("a document whose kind Dispatch left out at the cut", () => {
  for (const shape of ["bytes", "picture"] as const) {
    // If this test fails because it is brittle, delete it.
    test(`a ${shape} picture line names its kind left out in words, and a file's kind as before`, async () => {
      const scenario = producer.scenarios[shape];
      const recorded = replay(producer);
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        recorded.fetch
      );
      const address = (slug: string) => `dispatch://${scenario.issue}/artifact/${slug}@v1`;
      const read = await readPictures(
        client,
        [address(scenario.slug), address("data-txt")],
        undefined,
        new ReadCut(producer.cut)
      );

      expect(read.lines).toEqual([
        "Pictures:",
        `- not shown: ${address(scenario.slug)} (plan.md's kind is left out at ${producer.cut}, so it is not shown as a picture)`,
        `- not shown: ${address("data-txt")} (data.txt is a file, not a picture)`,
      ]);
      expect(read.images).toEqual([]);
      expect(recorded.requests.some((route) => route.includes("/versions/"))).toBe(false);
    });
  }

  // If this test fails because it is brittle, delete it.
  test("the current server's picture cases print the base CLI's actual picture-result lines", async () => {
    const scenario = base.scenarios.picture;
    const recorded = replay(base, "picture-issue");
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      recorded.fetch
    );
    const addresses = [scenario.slug, "data-txt"].map(
      (slug) => `dispatch://${scenario.issue}/artifact/${slug}@v1`
    );
    const read = await readPictures(client, addresses, undefined, new ReadCut(base.cut));
    expect(base.runs["picture-issue"]?.picture_lines.length).toBe(3);
    expect(read.lines).toEqual(base.runs["picture-issue"]?.picture_lines);
    expect(read.images).toEqual([]);
  });
});

const BASE_SERVED_CASES: readonly ReaderCase[] = READER_CASES.filter((name) => name !== "inbox");

function withLegionLine(stdout: string): string {
  const coverage = "the spec's coverage now, ";
  const labels = "Labels: none\n";
  expect([coverage, labels].map((part) => stdout.split(part).length)).toEqual([2, 2]);
  return stdout
    .replace(coverage, `${coverage}what Legion does with the issue now, `)
    .replace(labels, `${labels}Legion: left out at ${base.cut}\n`);
}

function withCheckInNotices(stdout: string): string {
  const references = "the issue's references now, ";
  const section = "\nReferences:\n";
  expect([references, section].map((part) => stdout.split(part).length)).toEqual([2, 2]);
  return stdout
    .replace(references, `${references}${LEFT_OUT.checkIn}, `)
    .replace(section, `\nCheck-in: left out at ${base.cut}${section}`);
}

function withTheCodeOfV2(stdout: string): string {
  return stdout.replace(/^FILE_STORE_UNAVAILABLE: /, "FILE_STORE_UNCONFIGURED: ");
}

describe("the current server's answers keep the base reader's output", () => {
  test("the base server's answers hold no GET /api/v2/me/inbox, the read dispatch inbox sends", () => {
    expect(
      base.exchanges.filter((exchange) => exchange.route.startsWith("/api/v2/me/inbox"))
    ).toEqual([]);
    expect(READER_CASES.filter((name) => !BASE_SERVED_CASES.includes(name))).toEqual(["inbox"]);
  });
  for (const name of BASE_SERVED_CASES) {
    // If this test fails because it is brittle, delete it.
    test(`${name}: stdout, stderr and exit match the real base dispatch.js`, async () => {
      const result = await runCapturedCli(base, name, makeDirectory());
      const expected = base.runs[name];
      if (expected === undefined) throw new Error(`Missing base invocation ${name}`);
      const output = outputOf(expected);
      const stdout = withTheCodeOfV2(output.stdout);
      expect({ code: result.code, stdout: result.stdout, stderr: result.stderr }).toEqual({
        ...output,
        stdout: name.endsWith("-issue") ? withCheckInNotices(withLegionLine(stdout)) : stdout,
      });
    });
  }
});
