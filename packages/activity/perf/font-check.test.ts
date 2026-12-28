import { expect, test } from "bun:test";
import { join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { controlVerdict, type FontFailure, fontFailures } from "./font-check";

// Dispatch's own stylesheet and font file: the check must pass the stylesheet Dispatch ships.
const dispatchStyles = join(import.meta.dir, "../../dispatch/web/src/styles.css");
const fontFile = join(
  import.meta.dir,
  "../../dispatch/web/src/fonts/inter/InterVariable-subset.woff2"
);
const css = await Bun.file(dispatchStyles).text();

/** Reads a file the stylesheet names, as a server that serves Dispatch's sources would. */
async function fromDispatch(path: string) {
  const file = Bun.file(fileURLToPath(new URL(path, pathToFileURL(dispatchStyles))));
  return (await file.exists()) ? new Uint8Array(await file.arrayBuffer()) : null;
}

const reasons = (failures: FontFailure[]) => failures.map(({ reason }) => reason);

// The face whose file is Dispatch's font file, found by its file, not by its name.
const faces = [...css.matchAll(/@font-face\s*{[^}]*}/g)].map(([face]) => face);
const fontFace = faces.find((face) => {
  const source = /url\(["']?([^"')]+)["']?\)/.exec(face)?.[1];
  return (
    source !== undefined &&
    fileURLToPath(new URL(source, pathToFileURL(dispatchStyles))) === fontFile
  );
});

test("the font check passes Dispatch's own stylesheet and font file", async () => {
  expect(await fontFailures(css, fromDispatch)).toEqual([]);
});

test("the font check fails Dispatch's stylesheet without the face of its font file", async () => {
  expect(fontFace).toBeDefined();
  const without = css.replace(fontFace ?? "", "");
  // Its other faces stay, so the check fails on the missing face, not on a stylesheet with none.
  expect(faces.length).toBeGreaterThan(1);
  expect(without).toContain("@font-face");
  const failures = await fontFailures(without, fromDispatch);
  expect(reasons(failures)).toEqual(["no-face"]);
  // The failure names the face it misses, as Dispatch's stylesheet names it.
  const family = /font-family:\s*["']?([^"';]+)["']?\s*;/.exec(fontFace ?? "")?.[1];
  expect(family).toBeDefined();
  expect(failures[0]?.text).toContain(family ?? "");
  // The control takes this failure as the one it plants.
  expect(controlVerdict([], failures).state).toBe("fails as it must");
});

test("the font check names a font file that is not served or not Dispatch's", async () => {
  expect(reasons(await fontFailures(css, async () => null))).toEqual(["not-served"]);
  expect(reasons(await fontFailures(css, async () => new Uint8Array([1, 2, 3])))).toEqual([
    "not-dispatch-file",
  ]);
});

test("the control fails as it must only for the reason it plants", async () => {
  const noFace = await fontFailures(css.replace(fontFace ?? "", ""), fromDispatch);
  const notServed = await fontFailures(css, async () => null);
  expect(controlVerdict([], [...noFace, ...noFace])).toMatchObject({
    ok: true,
    state: "fails as it must",
  });
  // Without the import the check passes: the control is broken.
  expect(controlVerdict([], [])).toMatchObject({ ok: false, state: "broken" });
  // Another failure than the planted one: the control proves nothing about the import.
  const other = controlVerdict([], [...noFace, ...notServed]);
  expect(other).toMatchObject({ ok: false, state: "broken" });
  expect(other.text).toContain(notServed[0]?.text ?? "");
  // The build that keeps the import fails too: a failure without it proves nothing.
  expect(controlVerdict(notServed, noFace)).toMatchObject({ ok: false, state: "unknown" });
  // A build that wrote no stylesheet checked nothing.
  for (const verdict of [controlVerdict(null, noFace), controlVerdict([], null)]) {
    expect(verdict).toMatchObject({ ok: false, state: "unknown" });
  }
});
