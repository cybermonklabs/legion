import { describe, expect, test } from "bun:test";
import goUnicodeIsSpace from "../fixtures/go-unicode-isspace.json";
import { ciTargetSource } from "./check-results-words";
import type { CheckBlock } from "./dispatch-api";
import { goBlankPattern, goTrimSpace } from "./go-blank";

describe("goBlankPattern", () => {
  // The pattern writes Go's `unicode.IsSpace` set out, and the rows of its readers pin the two
  // characters a person meets: `dispatch artifact`'s create rows
  // (packages/envoy-client/src/__tests__/dispatch-execute.test.ts), a rating's reason
  // (./legion-api.test.ts, packages/pi-shared/src/legion-phase-ops.test.ts) and, for U+0085, a
  // role's name as the Envoy listener trims it (packages/pi-envoy/extensions/envoy.test.ts).
  // Nothing but this test holds the whole set, so a hand edit that drops one scalar, or a raise
  // of Go that moves the set, would otherwise be silent on this side. The committed list is what
  // both languages read: Go's own predicate is held to it by
  // TestUnicodeIsSpaceReportsTheCommittedScalars
  // (packages/envoy/internal/dispatch/text/whitespace_fixture_test.go).
  test("calls blank exactly the scalars the committed list holds", () => {
    const listed = new Set(goUnicodeIsSpace.scalars.map((written) => Number.parseInt(written, 16)));
    expect(listed.size).toBe(goUnicodeIsSpace.scalars.length);

    const blankNotListed: number[] = [];
    const listedNotBlank: number[] = [];
    for (let code = 0; code <= 0x10ffff; code++) {
      const blank = goBlankPattern.test(String.fromCodePoint(code));
      if (blank && !listed.has(code)) {
        blankNotListed.push(code);
      } else if (listed.has(code) && !blank) {
        listedNotBlank.push(code);
      }
    }
    if (blankNotListed.length === 0 && listedNotBlank.length === 0) return;

    const codePoints = (codes: number[]): string =>
      codes.map((code) => `U+${code.toString(16).toUpperCase().padStart(4, "0")}`).join(", ");
    const moved: string[] = [];
    if (blankNotListed.length > 0) {
      moved.push(
        `  goBlankPattern calls ${codePoints(blankNotListed)} blank, which the list does not hold.`
      );
    }
    if (listedNotBlank.length > 0) {
      moved.push(
        `  the list holds ${codePoints(listedNotBlank)}, which goBlankPattern calls content.`
      );
    }
    throw new Error(
      `goBlankPattern and packages/contracts/fixtures/go-unicode-isspace.json disagree:\n` +
        `${moved.join("\n")}\n` +
        "This test ran the pattern over every scalar from 0 to 10FFFF, so the characters above " +
        "are where the pattern in ./go-blank.ts stands now; the list is what Go's " +
        "unicode.IsSpace reported when the list was written. Which side moved is in the Go test " +
        "that measures the same list (TestUnicodeIsSpaceReportsTheCommittedScalars, " +
        "packages/envoy/internal/dispatch/text): green there and Go has not moved, so the " +
        "pattern was edited; red there too and Go or its Unicode version moved, so both were " +
        "measured from a Go that is gone. `dispatch artifact` reads this pattern to tell whether " +
        "the Dispatch server will call a create's content blank, and a rating's reason to tell " +
        "whether the daemon will; both servers read strings.TrimSpace, which trims what the list " +
        "holds: measure the pattern and the list again together, or the clients and the servers " +
        "read the same text differently."
    );
  });
});

describe("goTrimSpace", () => {
  // Go's strings.TrimSpace, which Dispatch trims an upload's name with (uploadExtensionOf):
  // U+0085 is cut and U+FEFF kept, the other way round from JavaScript's `trim` (GO_TRIM_SPLIT).
  test("cuts from both ends what Go's strings.TrimSpace cuts, and nothing else", () => {
    const rows: Array<[string, string]> = [
      ["cases.txt\u0085", "cases.txt"],
      ["\u0085cases.txt", "cases.txt"],
      ["notes.md\uFEFF", "notes.md\uFEFF"],
      ["\uFEFFnotes.md", "\uFEFFnotes.md"],
      ["\t x \n", "x"],
      ["\t\n\v\f\r \u0085\u00A0\u1680\u2000\u200A\u2028\u2029\u202F\u205F\u3000", ""],
      ["", ""],
      [" a \u0085 b ", "a \u0085 b"],
    ];
    expect(rows.map(([text]) => [text, goTrimSpace(text)])).toEqual(rows);
  });
});

// The job's page stays apart from the words, so a reader that links it never cuts it out of them.
test("target configuration words trim Go space and retain the byte-order mark", () => {
  const jobUrl = "https://github.com/acme/widgets/actions/runs/9001/job/77";
  const rows: Array<[string, string]> = [
    ["\u0085race\u0085", "//proof:test; configuration race"],
    ["\uFEFFrace\uFEFF", "//proof:test; configuration \uFEFFrace\uFEFF"],
    ["\u0085 \t", "//proof:test"],
    [" \n\t", "//proof:test"],
  ];
  expect(
    rows.map(([configuration]) => [
      configuration,
      ciTargetSource({
        ci_config: configuration,
        ci: { job_url: jobUrl, target: "//proof:test" },
      } as CheckBlock),
    ])
  ).toEqual(rows.map(([configuration, words]) => [configuration, { jobUrl, words }]));
});
