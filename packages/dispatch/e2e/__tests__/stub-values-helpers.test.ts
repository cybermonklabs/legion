/** Unit tests for the pure helpers of `e2e/stub/answers/values.ts` (`values-helpers.ts`, and
 *  `compareJsonValue` and `summariseRun` in `compare.ts`). */
import { describe, expect, test } from "bun:test";

import { entryChunkFromIndexHtml } from "../stub/answers/builders/shell";
import { compareJsonValue, summariseRun } from "../stub/answers/compare";
import { inventoryById } from "../stub/answers/inventory";
import { proofCommentCiting, proofInventory } from "../stub/answers/inventory/proof";
import { readbackInventory } from "../stub/answers/inventory/readback";
import { findWriteLine } from "../stub/answers/readback";
import { rowChecks } from "../stub/answers/rowcheck";
import { readbackRows } from "../stub/answers/rows/readback";
import { statesById } from "../stub/answers/states";
import { readbackState } from "../stub/answers/states/readback";
import { displayText, substituteTokens } from "../stub/answers/trees";
import type { JsonCompareKind } from "../stub/answers/types";
import {
  buildRequestUrl,
  captureFilename,
  fillTemplate,
  format204Capture,
  partitionStateEntries,
  planTableNamedReads,
  resolveAnswerBoundReads,
} from "../stub/answers/values-helpers";
import { WRITES_TABLE } from "../stub/answers/writes";

describe("values-helpers (plan D5, D6, D7)", () => {
  test("entryChunkFromIndexHtml reads the built entry chunk script src", () => {
    const html = `<!doctype html><html><head><script type="module" crossorigin src="/assets/index-AbC12345.js"></script></head><body></body></html>`;
    expect(entryChunkFromIndexHtml(html)).toBe("/assets/index-AbC12345.js");
  });

  test("entryChunkFromIndexHtml throws when index.html has no /assets/ script", () => {
    expect(() => entryChunkFromIndexHtml("<html><head></head></html>")).toThrow(
      /web\/dist\/index\.html/
    );
  });

  test("buildRequestUrl encodes scalar and array query parameters", () => {
    expect(
      buildRequestUrl("http://127.0.0.1:4100", "/api/v1/me/replies", {
        kind: "reply,agent",
        limit: "1",
      })
    ).toBe("http://127.0.0.1:4100/api/v1/me/replies?kind=reply%2Cagent&limit=1");
    expect(
      buildRequestUrl("http://127.0.0.1:4100", "/api/v1/issues", {
        status: ["open", "in_progress"],
      })
    ).toBe("http://127.0.0.1:4100/api/v1/issues?status=open&status=in_progress");
  });

  test("planTableNamedReads separates pre-bindable reads from answerPointer reads", () => {
    const writeUrl = "http://127.0.0.1:4100/api/v1/issues/CORE-2/comments";
    const line = findWriteLine(WRITES_TABLE, "POST", writeUrl);
    expect(line).toBeDefined();
    if (line === undefined) return;
    const req = {
      method: "POST",
      url: writeUrl,
      body: { body: "Follows dispatch://OPS-1." },
    };
    const relations = { ancestors: { "CORE-2": ["CORE-1"] } };
    const planned = planTableNamedReads(line, req, relations);

    expect(planned.answerBound.map((r) => r.route)).toEqual(["/api/v1/comments/{id}"]);
    expect(planned.preReads.map((r) => r.path)).toEqual([
      "/api/v1/issues/CORE-2/comments",
      "/api/v1/issues/CORE-2",
      "/api/v1/issues/OPS-1",
      "/api/v1/issues/OPS-1/references",
      "/api/v1/issues/CORE-1",
      "/api/v1/issues",
      "/api/v1/issues/CORE-2/events",
      "/api/v1/issues/CORE-2/collaborators",
      "/api/v1/events/log",
      "/auth/whoami",
    ]);

    const resolvedAnswer = resolveAnswerBoundReads(
      planned.answerBound,
      line,
      req,
      { status: 201, body: { id: "c0ffee00-1111-4222-8333-444455556666" } },
      relations
    );
    expect(resolvedAnswer.map((r) => r.path)).toEqual([
      "/api/v1/comments/c0ffee00-1111-4222-8333-444455556666",
    ]);
  });

  test("planTableNamedReads sends /api/v1/me/replies with the agent replies too", () => {
    const writeUrl = "http://127.0.0.1:4100/api/v1/me/agents/s1/state";
    const line = findWriteLine(WRITES_TABLE, "PUT", writeUrl);
    expect(line).toBeDefined();
    if (line === undefined) return;
    const planned = planTableNamedReads(
      line,
      { method: "PUT", url: writeUrl, body: { read_replies: ["r-1"] } },
      {}
    );
    const repliesRead = planned.preReads.find((r) => r.template === "/api/v1/me/replies");
    expect(repliesRead?.query).toEqual({ kind: "reply,agent" });
  });

  test("planTableNamedReads reads the search records an hour either side of the plan", () => {
    const writeUrl = "http://127.0.0.1:4100/api/v1/search-records/sr-1/opened-hits";
    const line = findWriteLine(WRITES_TABLE, "POST", writeUrl);
    expect(line).toBeDefined();
    if (line === undefined) return;
    const now = new Date("2026-12-06T01:00:00.000Z");
    const planned = planTableNamedReads(line, { method: "POST", url: writeUrl, body: {} }, {}, now);
    const recordsRead = planned.preReads.find((r) => r.template === "/api/v1/search-records");
    expect(recordsRead?.query).toEqual({
      from: "2026-12-06T00:00:00.000Z",
      to: "2026-12-06T02:00:00.000Z",
    });
  });

  test("partitionStateEntries orders reads before refused writes before 2xx writes", () => {
    const partitioned = partitionStateEntries(readbackInventory, readbackState);
    expect(partitioned.reads.map((e) => e.id)).toEqual([
      "readback-issue-comments",
      "readback-inbox",
      "readback-projects",
    ]);
    expect(partitioned.refusedWrites.map((e) => e.id)).toEqual(["readback-comment-refused"]);
    expect(partitioned.okWrites.map((e) => e.id)).toEqual(["readback-comment", "readback-snooze"]);
    expect(partitioned.loggedOut).toEqual([]);
  });

  test("format204Capture and captureFilename encode empty 204 response bytes in base64", () => {
    expect(captureFilename("proof-thread-read-mark")).toBe("proof-thread-read-mark.answer.json");
    const json = JSON.parse(
      format204Capture(
        "proof-thread-read-mark",
        { method: "PUT", url: "http://127.0.0.1:4100/api/v1/me/threads/t1/read" },
        { status: 204, contentType: null, contentLength: null, body: new Uint8Array(0) }
      )
    );
    expect(json).toEqual({
      entry: "proof-thread-read-mark",
      request: {
        method: "PUT",
        url: "http://127.0.0.1:4100/api/v1/me/threads/t1/read",
      },
      response: {
        status: 204,
        contentType: null,
        contentLength: null,
        base64: "",
      },
    });
  });

  test("fillTemplate URI-encodes parameters and throws on missing parameters", () => {
    expect(fillTemplate("/api/v1/issues/{key}/comments", { key: "CORE-2" })).toBe(
      "/api/v1/issues/CORE-2/comments"
    );
    expect(fillTemplate("/api/v1/issues/{key}/comments", { key: "a/b %" })).toBe(
      "/api/v1/issues/a%2Fb%20%25/comments"
    );
    expect(() => fillTemplate("/api/v1/issues/{key}", {})).toThrow(/Missing path parameter/);
  });

  test("summariseRun fails a run that compared no entry of a non-empty inventory", () => {
    expect(summariseRun([], ["a", "b"])).toEqual({
      ok: false,
      lines: [
        "NOT RUN a: an inventory entry this run did not compare",
        "NOT RUN b: an inventory entry this run did not compare",
        "ran 0 of 2 inventory entries",
      ],
    });
  });

  test("compareJsonValue compares live frames and doc ProseMirror JSON with minted fields", () => {
    const expected = [{ type: "snapshot", sub: "s1", seq: 1, body: { count: 2 } }];
    const same = [{ type: "snapshot", sub: "s1", seq: 99, body: { count: 2 } }];
    const drifted = [{ type: "snapshot", sub: "s1", seq: 99, body: { count: 3 } }];
    const fields = {
      compare: [{ kind: "value" as const, pointer: "/0" }],
      minted: ["/0/seq"],
    };
    expect(compareJsonValue("pipeline", expected, fields, same)).toEqual([]);
    expect(compareJsonValue("pipeline", expected, fields, drifted)).toEqual([
      { route: "pipeline", pointer: "/0/body/count", expected: "2", got: "3" },
    ]);
  });

  test("present requires non-null values on both sides and accepts false, zero and empty text", () => {
    const fields = { compare: [{ kind: "present" as const, pointer: "/value" }], minted: [] };
    for (const value of [false, 0, ""]) {
      expect(compareJsonValue("doc", { value }, fields, { value })).toEqual([]);
      expect(compareJsonValue("doc", { value }, fields, { value: null })).toEqual([
        { route: "doc", pointer: "/value", expected: "present", got: "null" },
      ]);
      expect(compareJsonValue("doc", { value }, fields, {})).toEqual([
        { route: "doc", pointer: "/value", expected: "present", got: "absent" },
      ]);
      expect(compareJsonValue("doc", { value: null }, fields, { value })).toEqual([
        { route: "doc", pointer: "/value", expected: "present", got: "builder value is null" },
      ]);
      expect(compareJsonValue("doc", {}, fields, { value })).toEqual([
        { route: "doc", pointer: "/value", expected: "present", got: "builder value is absent" },
      ]);
    }
    expect(compareJsonValue("doc", { value: null }, fields, { value: null })).toEqual([
      { route: "doc", pointer: "/value", expected: "present", got: "builder value is null" },
    ]);
  });

  test("a pointer absent from both answers cannot satisfy any JSON comparison", () => {
    for (const kind of ["value", "length", "present", "type"] satisfies JsonCompareKind[]) {
      expect(
        compareJsonValue("doc", {}, { compare: [{ kind, pointer: "/missing" }], minted: [] }, {})
      ).toEqual([
        {
          route: "doc",
          pointer: "/missing",
          expected: "a field to compare",
          got: "absent in both answers",
        },
      ]);
    }
  });

  test("tree tokens substitute dollar sequences literally in markdown, leaves and attributes", () => {
    const token = "$&/$1/$$/$`/$'";
    const input = {
      text: "{{value}} and {{value}}",
      content: [{ text: "{{value}}", marks: [{ attrs: { href: "/{{value}}" } }] }],
    };
    expect(substituteTokens(input, { value: token })).toEqual({
      text: `${token} and ${token}`,
      content: [{ text: token, marks: [{ attrs: { href: `/${token}` } }] }],
    });
    expect(input.content[0]?.text).toBe("{{value}}");
    const resolved = displayText("block-address-excerpt", { issueKey: token, blockId: token });
    const markdown = `Decided: dispatch://${token}/artifact/plan-md#b-${token} holds.`;
    expect(resolved.markdown).toBe(markdown);
    expect(resolved.tree.content[0]?.content?.[0]?.text).toBe(markdown);
  });

  test("readbackRows produce rowChecks for rows (a), (b), (c) and not (d)", () => {
    const checks = rowChecks(readbackRows, inventoryById, statesById);
    expect(
      checks.map((c) => ({
        title: c.title,
        write: c.write.id,
        gets: c.gets.map((g) => g.id),
      }))
    ).toEqual([
      {
        title: "(a) a comment, then its issue's comments @pr",
        write: "readback-comment",
        gets: ["readback-issue-comments"],
      },
      {
        title: "(b) a snooze, then the Inbox @pr",
        write: "readback-snooze",
        gets: ["readback-inbox"],
      },
      {
        title: "(c) a comment, then the projects @pr",
        write: "readback-comment",
        gets: ["readback-projects"],
      },
    ]);
    expect(proofInventory.some((e) => e.id === proofCommentCiting.id)).toBe(true);
  });
});
