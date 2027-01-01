import { Sign } from "../forms/Sign";

export const KIND_GLYPH_NAMES = [
  "agent",
  "approval",
  "comment",
  "decision",
  "handoff",
  "message",
  "question",
] as const;

export type KindGlyphName = (typeof KIND_GLYPH_NAMES)[number];

export function KindGlyph({ kind }: { readonly kind: KindGlyphName }) {
  return (
    <Sign
      className="inline-block size-[1em] shrink-0 align-[-0.125em]"
      data-kind-glyph={kind}
      sign={kind === "agent" ? "author-agent" : kind}
    />
  );
}
