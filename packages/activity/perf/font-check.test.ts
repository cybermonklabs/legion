import { expect, test } from "bun:test";
import { join } from "node:path";
import { controlVerdict, fontFailures } from "./font-check";

const fontFile = join(
  import.meta.dir,
  "../../dispatch/web/src/fonts/inter/InterVariable-subset.woff2"
);
const face = `@font-face{font-family:"Dispatch Inter";src:url(/assets/inter.woff2) format("woff2")}`;
const noFace = 'The stylesheet has no @font-face for "Dispatch Inter".';

test("the font check passes a stylesheet with Dispatch's face and Dispatch's file", async () => {
  const bytes = new Uint8Array(await Bun.file(fontFile).arrayBuffer());
  expect(await fontFailures(`body{color:red}${face}`, async () => bytes)).toEqual([]);
});

test("the font check names what is wrong with a stylesheet", async () => {
  expect(await fontFailures("body{color:red}", async () => null)).toEqual([noFace]);
  expect(await fontFailures(face, async () => null)).toEqual([
    "The font file /assets/inter.woff2 is not served.",
  ]);
  expect(await fontFailures(face, async () => new Uint8Array([1, 2, 3]))).toEqual([
    "The font file /assets/inter.woff2 is not Dispatch's InterVariable-subset.woff2.",
  ]);
});

test("the control fails as it must only for the reason it plants", () => {
  expect(controlVerdict([], [noFace, noFace]).ok).toBe(true);
  // Without the import the check passes: the control is broken.
  const passed = controlVerdict([], []);
  expect([passed.ok, passed.text.split(":")[0]]).toEqual([false, "BROKEN"]);
  // Another failure than the planted one: the control proves nothing about the import.
  const other = controlVerdict([], [noFace, "The font file /a.woff2 is not served."]);
  expect([other.ok, other.text.split(":")[0]]).toEqual([false, "BROKEN"]);
  expect(other.text.endsWith("\nThe font file /a.woff2 is not served.")).toBe(true);
  // The build that keeps the import fails too: a failure without it proves nothing.
  const kept = controlVerdict(["The font file /a.woff2 is not served."], [noFace]);
  expect([kept.ok, kept.text.split(":")[0]]).toEqual([false, "UNKNOWN"]);
  // A build that wrote no stylesheet checked nothing.
  for (const verdict of [controlVerdict(null, [noFace]), controlVerdict([], null)]) {
    expect([verdict.ok, verdict.text.split(":")[0]]).toEqual([false, "UNKNOWN"]);
  }
});
