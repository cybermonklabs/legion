// The font part of c-prototype (perf/c-prototype.ts): the stylesheet holds Dispatch's face for
// Inter and names Dispatch's own font file; and the verdict of its negative control.
import { join } from "node:path";

// Dispatch's own face for Inter (packages/dispatch/web/src/styles.css).
const dispatchFont = "Dispatch Inter";
const dispatchFontFile = join(
  import.meta.dir,
  "../../dispatch/web/src/fonts/inter/InterVariable-subset.woff2"
);

// The failure the control plants: the stylesheet without Dispatch's import has no Dispatch face.
const noDispatchFace = `The stylesheet has no @font-face for "${dispatchFont}".`;

/** The failures of the font check on one stylesheet; `fetchAsset` reads a file it names. */
export async function fontFailures(
  css: string,
  fetchAsset: (path: string) => Promise<Uint8Array | null>
) {
  const failures: string[] = [];
  const faces = [...css.matchAll(/@font-face\s*{([^}]*)}/g)].map(([, body]) => body ?? "");
  const face = faces.find((body) =>
    new RegExp(`font-family:\\s*["']?${dispatchFont}["']?\\s*;`).test(body)
  );
  if (!face) return [noDispatchFace];
  const source = /url\(["']?([^"')]+\.woff2)["']?\)/.exec(face)?.[1];
  if (!source) return [`The "${dispatchFont}" face names no woff2 file.`];
  const bytes = await fetchAsset(source);
  const expected = new Uint8Array(await Bun.file(dispatchFontFile).arrayBuffer());
  if (!bytes) failures.push(`The font file ${source} is not served.`);
  else if (Buffer.compare(Buffer.from(bytes), Buffer.from(expected)) !== 0) {
    failures.push(`The font file ${source} is not Dispatch's InterVariable-subset.woff2.`);
  }
  // Dispatch applies the face only under html[data-issue-page-drawn], its issue page; its other
  // pages, like these, use the theme's --font-sans. So the check asks for the face and its file.
  return failures;
}

/**
 * The control's verdict, from the font check's failures on the build that keeps Dispatch's
 * import (`kept`) and on the same build without it (`dropped`); null when a build wrote no
 * stylesheet. It fails as it must only when `kept` passes and `dropped` fails for the planted
 * reason alone.
 */
export function controlVerdict(kept: string[] | null, dropped: string[] | null) {
  if (kept === null || dropped === null) {
    return { ok: false, text: "UNKNOWN: a control build wrote no stylesheet to check." };
  }
  if (kept.length > 0) {
    return {
      ok: false,
      text: `UNKNOWN: the build with Dispatch's import fails the font check too, so a failure without it proves nothing:\n${kept.join("\n")}`,
    };
  }
  if (dropped.length === 0) {
    return { ok: false, text: "BROKEN: the font check passed without Dispatch's stylesheet." };
  }
  const other = dropped.filter((failure) => failure !== noDispatchFace);
  if (other.length > 0) {
    return {
      ok: false,
      text: `BROKEN: without Dispatch's stylesheet the font check fails for another reason than the one planted:\n${other.join("\n")}`,
    };
  }
  return {
    ok: true,
    text: `Control fails as it must: with Dispatch's import the font check passes; without it, it fails only with: ${noDispatchFace}`,
  };
}
