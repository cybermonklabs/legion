// The font part of c-prototype (perf/c-prototype.ts): the stylesheet holds Dispatch's face for
// Inter and names Dispatch's own font file; and the verdict of its negative control.
import { join } from "node:path";

// Dispatch's own face for Inter (packages/dispatch/web/src/styles.css).
const dispatchFont = "Dispatch Inter";
const dispatchFontFile = join(
  import.meta.dir,
  "../../dispatch/web/src/fonts/inter/InterVariable-subset.woff2"
);

/** One failure of the font check: what is wrong, and the sentence that says it. */
export interface FontFailure {
  reason: "no-face" | "no-file-named" | "not-served" | "not-dispatch-file";
  text: string;
}

/** The failures of the font check on one stylesheet; `fetchAsset` reads a file it names. */
export async function fontFailures(
  css: string,
  fetchAsset: (path: string) => Promise<Uint8Array | null>
): Promise<FontFailure[]> {
  const faces = [...css.matchAll(/@font-face\s*{([^}]*)}/g)].map(([, body]) => body ?? "");
  const face = faces.find((body) =>
    new RegExp(`font-family:\\s*["']?${dispatchFont}["']?\\s*;`).test(body)
  );
  if (!face) {
    return [{ reason: "no-face", text: `The stylesheet has no @font-face for "${dispatchFont}".` }];
  }
  const source = /url\(["']?([^"')]+\.woff2)["']?\)/.exec(face)?.[1];
  if (!source) {
    return [{ reason: "no-file-named", text: `The "${dispatchFont}" face names no woff2 file.` }];
  }
  const bytes = await fetchAsset(source);
  const expected = new Uint8Array(await Bun.file(dispatchFontFile).arrayBuffer());
  // Dispatch applies the face only under html[data-issue-page-drawn], its issue page; its other
  // pages, like these, use the theme's --font-sans. So the check asks for the face and its file.
  if (!bytes) return [{ reason: "not-served", text: `The font file ${source} is not served.` }];
  if (Buffer.compare(Buffer.from(bytes), Buffer.from(expected)) !== 0) {
    return [
      {
        reason: "not-dispatch-file",
        text: `The font file ${source} is not Dispatch's InterVariable-subset.woff2.`,
      },
    ];
  }
  return [];
}

/**
 * The control's verdict, from the font check's failures on the build that keeps Dispatch's
 * import (`kept`) and on the same build without it (`dropped`); null when a build wrote no
 * stylesheet. It fails as it must only when `kept` passes and `dropped` fails for the planted
 * reason alone: the stylesheet without Dispatch's import has no Dispatch face.
 */
export function controlVerdict(kept: FontFailure[] | null, dropped: FontFailure[] | null) {
  if (kept === null || dropped === null) {
    return {
      ok: false,
      state: "unknown",
      text: "UNKNOWN: a control build wrote no stylesheet to check.",
    } as const;
  }
  if (kept.length > 0) {
    return {
      ok: false,
      state: "unknown",
      text: `UNKNOWN: the build with Dispatch's import fails the font check too, so a failure without it proves nothing:\n${kept.map(({ text }) => text).join("\n")}`,
    } as const;
  }
  if (dropped.length === 0) {
    return {
      ok: false,
      state: "broken",
      text: "BROKEN: the font check passed without Dispatch's stylesheet.",
    } as const;
  }
  const other = dropped.filter(({ reason }) => reason !== "no-face");
  if (other.length > 0) {
    return {
      ok: false,
      state: "broken",
      text: `BROKEN: without Dispatch's stylesheet the font check fails for another reason than the one planted:\n${other.map(({ text }) => text).join("\n")}`,
    } as const;
  }
  return {
    ok: true,
    state: "fails as it must",
    text: `Control fails as it must: with Dispatch's import the font check passes; without it, it fails only with: ${dropped[0]?.text}`,
  } as const;
}
