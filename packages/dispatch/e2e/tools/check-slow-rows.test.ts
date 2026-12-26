import { describe, expect, test } from "bun:test";

import { judge, markersIn, type Row } from "./check-slow-rows";

function row(file: string, line: number, title: string, ms: number): Row {
  return { file, line, ms, project: "chromium", title };
}

describe("check-slow-rows", () => {
  test("pairs direct, multiline and looped markers on imported pushTest without excusing an adjacent unmarked slow call", () => {
    const source = [
      'import { pushTest } from "./push-rig";',
      "",
      "// SLOW(>=2s): Direct single-line slow push row.",
      'pushTest("direct slow row", async () => {});',
      "",
      "// SLOW(>=2s): Multiline push row.",
      "pushTest(",
      '  "multiline slow row",',
      "  async () => {}",
      ");",
      "",
      'for (const stage of ["first", "second"]) {',
      "  // SLOW(>=2s): Looped push row.",
      "  pushTest(",
      '    "looped " + stage,',
      "    async () => {}",
      "  );",
      "}",
      "",
      "// SLOW(>=2s): Marked row before unmarked neighbor.",
      'pushTest("marked neighbor", async () => {});',
      'pushTest("unmarked slow neighbor", async () => {});',
    ].join("\n");

    const markers = markersIn("push-device.e2e.ts", source);
    expect(
      markers.map(({ kind, line, target, targetEnd }) => ({ kind, line, target, targetEnd }))
    ).toEqual([
      { kind: "test", line: 3, target: 4, targetEnd: 4 },
      { kind: "test", line: 6, target: 7, targetEnd: 7 },
      { kind: "test", line: 13, target: 14, targetEnd: 14 },
      { kind: "test", line: 20, target: 21, targetEnd: 21 },
    ]);

    const rows = [
      row("push-device.e2e.ts", 4, "direct slow row", 2400),
      row("push-device.e2e.ts", 7, "multiline slow row", 2500),
      row("push-device.e2e.ts", 14, "looped first", 2100),
      row("push-device.e2e.ts", 14, "looped second", 2200),
      row("push-device.e2e.ts", 21, "marked neighbor", 2300),
      row("push-device.e2e.ts", 22, "unmarked slow neighbor", 2600),
    ];

    const verdict = judge(rows, markers, 2000);
    expect(verdict.unmarked).toEqual([
      {
        file: "push-device.e2e.ts",
        line: 22,
        ms: 2600,
        project: "chromium",
        title: "unmarked slow neighbor",
      },
    ]);
    expect(verdict.stale).toEqual([]);
    expect(verdict.markersUsed).toBe(4);
  });

  test("pairs renamed and multiline named imports of pushTest from ./push-rig and scopes describe blocks", () => {
    const source = [
      "import {",
      "  type PushRig,",
      "  pushTest as deviceTest,",
      '} from "./push-rig";',
      "",
      "// SLOW(>=2s): Describe block for cookie-gated push rows.",
      'deviceTest.describe("behind a cookie gate", () => {',
      '  deviceTest("inside slow describe", async () => {});',
      "});",
      "",
      'deviceTest("outside slow describe", async () => {});',
    ].join("\n");

    const markers = markersIn("push-device.e2e.ts", source);
    expect(markers).toEqual([
      {
        file: "push-device.e2e.ts",
        kind: "describe",
        line: 6,
        reason: "Describe block for cookie-gated push rows.",
        target: 7,
        targetEnd: 9,
      },
    ]);

    const rows = [
      row("push-device.e2e.ts", 8, "inside slow describe", 2700),
      row("push-device.e2e.ts", 11, "outside slow describe", 2800),
    ];

    const verdict = judge(rows, markers, 2000);
    expect(verdict.unmarked).toEqual([
      {
        file: "push-device.e2e.ts",
        line: 11,
        ms: 2800,
        project: "chromium",
        title: "outside slow describe",
      },
    ]);
    expect(verdict.stale).toEqual([]);
    expect(verdict.markersUsed).toBe(1);
  });

  test("rejects unrelated sources and type-only imports while keeping direct test, test.extend and stubbed aliases", () => {
    const source = [
      'import type { pushTest as TypeOnlyPush } from "./push-rig";',
      'import { type pushTest as InlineTypePush } from "./push-rig";',
      'import { pushTest as OtherPush } from "./other-rig";',
      'import { test } from "./test";',
      "",
      "const extended = test.extend({});",
      "const stub = stubbed({});",
      "",
      "// SLOW(>=2s): Direct test.",
      'test("direct", async () => {});',
      "// SLOW(>=2s): Local extend alias.",
      'extended("extended", async () => {});',
      "// SLOW(>=2s): Local stubbed alias.",
      'stub("stub", async () => {});',
      "// SLOW(>=2s): Must not match type-only import.",
      'TypeOnlyPush("type-only", async () => {});',
      "// SLOW(>=2s): Must not match inline type import.",
      'InlineTypePush("inline-type", async () => {});',
      "// SLOW(>=2s): Must not match other module.",
      'OtherPush("other", async () => {});',
    ].join("\n");

    const markers = markersIn("mixed.e2e.ts", source);
    expect(markers.map(({ line, target, title }) => ({ line, target, title }))).toEqual([
      { line: 9, target: 10, title: "direct" },
      { line: 11, target: 12, title: "extended" },
      { line: 13, target: 14, title: "stub" },
    ]);

    const verdict = judge(
      [
        row("mixed.e2e.ts", 10, "direct", 2300),
        row("mixed.e2e.ts", 12, "extended", 2400),
        row("mixed.e2e.ts", 14, "stub", 2500),
        row("mixed.e2e.ts", 16, "type-only", 2600),
        row("mixed.e2e.ts", 18, "inline-type", 2700),
        row("mixed.e2e.ts", 20, "other", 2800),
      ],
      markers,
      2000
    );
    expect(verdict.unmarked).toEqual([
      { file: "mixed.e2e.ts", line: 16, ms: 2600, project: "chromium", title: "type-only" },
      { file: "mixed.e2e.ts", line: 18, ms: 2700, project: "chromium", title: "inline-type" },
      { file: "mixed.e2e.ts", line: 20, ms: 2800, project: "chromium", title: "other" },
    ]);
    expect(verdict.stale).toEqual([]);
  });

  test("leaves pushTest unmarked without its named value import from exactly ./push-rig", () => {
    for (const declaration of [
      "",
      'import { pushTest } from "./other-rig";',
      'import type { pushTest } from "./push-rig";',
      'import { type pushTest } from "./push-rig";',
      'import pushTest from "./push-rig";',
      'import { another as pushTest } from "./push-rig";',
      'import { pushTest } from "./push-rig.ts";',
      '// import { pushTest } from "./push-rig";',
      '/* import { pushTest } from "./push-rig"; */',
    ]) {
      const source = [
        declaration,
        "// SLOW(>=2s): Not a push fixture value import.",
        'pushTest("not a push fixture", async () => {});',
      ].join("\n");
      const markers = markersIn("unrelated.e2e.ts", source);
      expect(markers).toEqual([]);
      const verdict = judge(
        [row("unrelated.e2e.ts", 3, "not a push fixture", 2400)],
        markers,
        2000
      );
      expect(verdict.unmarked).toEqual([
        {
          file: "unrelated.e2e.ts",
          line: 3,
          ms: 2400,
          project: "chromium",
          title: "not a push fixture",
        },
      ]);
      expect(verdict.stale).toEqual([]);
    }
  });

  for (const callee of ["test", "pushTest", "deviceTest"]) {
    test(`ends a split-closure ${callee}.describe marker at its call rather than the outside row`, () => {
      const source = [
        "import {",
        "  type PushRig,",
        `  pushTest${callee === "deviceTest" ? " as deviceTest" : ""},`,
        '} from "./push-rig";',
        "// SLOW(>=2s): Only the inside suite.",
        `${callee}.describe(`,
        '  "inside suite",',
        "  () => {",
        "    const delimiter = '});';",
        "    const nested = () => {",
        "      [delimiter].forEach((value) => {",
        "        void value;",
        "      });",
        "    };",
        "    /* }",
        "    ); */",
        "    nested();",
        `    ${callee}("inside", async () => {});`,
        "  }",
        ");",
        `${callee}("outside", async () => {});`,
      ].join("\n");

      const markers = markersIn("push-device.e2e.ts", source);
      expect(markers).toEqual([
        {
          file: "push-device.e2e.ts",
          kind: "describe",
          line: 5,
          reason: "Only the inside suite.",
          target: 6,
          targetEnd: 20,
        },
      ]);

      const outside = row("push-device.e2e.ts", 21, "outside", 2500);
      const slowInside = row("push-device.e2e.ts", 18, "inside", 2500);
      const bothSlow = judge([slowInside, outside], markers, 2000);
      expect(bothSlow.unmarked).toEqual([outside]);
      expect(bothSlow.stale).toEqual([]);
      expect(bothSlow.markersUsed).toBe(1);

      const fastInside = row("push-device.e2e.ts", 18, "inside", 1000);
      const onlyOutsideSlow = judge([fastInside, outside], markers, 2000);
      expect(onlyOutsideSlow.unmarked).toEqual([outside]);
      expect(onlyOutsideSlow.stale).toEqual(markers);
      expect(onlyOutsideSlow.markersUsed).toBe(0);

      const onlyInsideSlow = judge(
        [slowInside, row("push-device.e2e.ts", 21, "outside", 1000)],
        markers,
        2000
      );
      expect(onlyInsideSlow.unmarked).toEqual([]);
      expect(onlyInsideSlow.stale).toEqual([]);
      expect(onlyInsideSlow.markersUsed).toBe(1);
    });

    test(`does not share a ${callee} marker with the same leaf title at another positive location`, () => {
      const source = [
        "import {",
        "  type PushRig,",
        `  pushTest${callee === "deviceTest" ? " as deviceTest" : ""},`,
        '} from "./push-rig";',
        `${callee}.describe("one", () => {`,
        "  // SLOW(>=2s): Only this row.",
        `  ${callee}("cleanup", async () => {});`,
        "});",
        `${callee}.describe("two", () => {`,
        `  ${callee}("cleanup", async () => {});`,
        "});",
      ].join("\n");

      const markers = markersIn("push-device.e2e.ts", source);
      expect(markers).toEqual([
        {
          file: "push-device.e2e.ts",
          kind: "test",
          line: 6,
          reason: "Only this row.",
          target: 7,
          targetEnd: 7,
          title: "cleanup",
        },
      ]);

      const other = row("push-device.e2e.ts", 10, "cleanup", 2500);
      const slowMarked = row("push-device.e2e.ts", 7, "cleanup", 2500);
      const bothSlow = judge([slowMarked, other], markers, 2000);
      expect(bothSlow.unmarked).toEqual([other]);
      expect(bothSlow.stale).toEqual([]);
      expect(bothSlow.markersUsed).toBe(1);

      const fastMarked = row("push-device.e2e.ts", 7, "cleanup", 1000);
      const onlyOtherSlow = judge([fastMarked, other], markers, 2000);
      expect(onlyOtherSlow.unmarked).toEqual([other]);
      expect(onlyOtherSlow.stale).toEqual(markers);
      expect(onlyOtherSlow.markersUsed).toBe(0);

      const onlyMarkedSlow = judge(
        [slowMarked, row("push-device.e2e.ts", 10, "cleanup", 1000)],
        markers,
        2000
      );
      expect(onlyMarkedSlow.unmarked).toEqual([]);
      expect(onlyMarkedSlow.stale).toEqual([]);
      expect(onlyMarkedSlow.markersUsed).toBe(1);
    });
  }

  test("keeps title fallback for a report row without a positive registration line", () => {
    const markers = markersIn(
      "missing-line.e2e.ts",
      [
        "// SLOW(>=2s): The report omitted this row's location.",
        'test("missing line", async () => {});',
      ].join("\n")
    );
    const verdict = judge([row("missing-line.e2e.ts", 0, "missing line", 2500)], markers, 2000);
    expect(verdict.unmarked).toEqual([]);
    expect(verdict.stale).toEqual([]);
    expect(verdict.markersUsed).toBe(1);
  });

  test("judges stale boundary at 1499 ms vs 1500 ms and slow threshold at 2000 ms", () => {
    const source = [
      'import { pushTest } from "./push-rig";',
      "// SLOW(>=2s): Stale below 1500 ms.",
      'pushTest("below band", async () => {});',
      "// SLOW(>=2s): Earns band at 1500 ms.",
      'pushTest("in band", async () => {});',
      "// SLOW(>=2s): Slow at 2000 ms.",
      'pushTest("at slow bar", async () => {});',
    ].join("\n");

    const markers = markersIn("push-device.e2e.ts", source);
    const rows = [
      row("push-device.e2e.ts", 3, "below band", 1499),
      row("push-device.e2e.ts", 5, "in band", 1500),
      row("push-device.e2e.ts", 7, "at slow bar", 2000),
    ];

    const verdict = judge(rows, markers, 2000);
    expect(verdict.rowsRun).toBe(3);
    expect(verdict.rowsSlow).toBe(1);
    expect(verdict.markersFound).toBe(3);
    expect(verdict.markersUsed).toBe(2);
    expect(verdict.markersInBand).toBe(1);
    expect(verdict.unmarked).toEqual([]);
    expect(verdict.stale).toEqual([
      {
        file: "push-device.e2e.ts",
        kind: "test",
        line: 2,
        reason: "Stale below 1500 ms.",
        target: 3,
        targetEnd: 3,
        title: "below band",
      },
    ]);
  });
});
