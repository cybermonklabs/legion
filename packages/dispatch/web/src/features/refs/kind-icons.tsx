import type { ComponentRef, ReactNode } from "react";

import { useTextLeaf } from "../../components/kept";
import { useTooltips } from "../../components/tooltips";
import { REF_PICKER_KIND_NAMES, type RefPickerKind } from "./ref-picker";

/** A kind's glyph: the circle or the rect it draws, where it draws one, then its one or two
 *  paths. */
interface Glyph {
  readonly circle?: { readonly cx: string; readonly cy: string; readonly r: string };
  readonly rect?: {
    readonly height: string;
    readonly rx: string;
    readonly width: string;
    readonly x: string;
    readonly y: string;
  };
  readonly paths: readonly [string] | readonly [string, string];
}

/** The one glyph the four block kinds share. */
const BLOCK_GLYPH: Glyph = { paths: ["M6 4v16M9 7.5h9M9 12h9M9 16.5h5"] };

/** The glyph each kind wears. */
const GLYPHS: Readonly<Record<RefPickerKind, Glyph>> = {
  agent: {
    paths: ["M9.5 11.5h.01M14.5 11.5h.01M9.5 15h5M12 7V4"],
    rect: { height: "11", rx: "2.5", width: "16", x: "4", y: "7" },
  },
  ask: {
    circle: { cx: "12", cy: "12", r: "8" },
    paths: ["M9.8 9.5a2.3 2.3 0 1 1 3.3 2.1c-.9.5-1.1.9-1.1 1.9M12 16h.01"],
  },
  "ask-part": BLOCK_GLYPH,
  comment: { paths: ["M5 6.5h14v10H9l-4 3z", "M9 10h6M9 13h4"] },
  "comment-block": BLOCK_GLYPH,
  component: { paths: ["M12 3.5 19.5 8v8L12 20.5 4.5 16V8z", "M4.5 8 12 12.2 19.5 8M12 12.2v8.3"] },
  document: { paths: ["M7 3h7l3 3v15H7z", "M14 3v4h4M10 12h4M10 16h4"] },
  "document-block": BLOCK_GLYPH,
  issue: { circle: { cx: "12", cy: "12", r: "8" }, paths: ["M12 8v4l2.5 2"] },
  message: { paths: ["M5 6.5h14v10H9l-4 3z", "M9 10h6M9 13h6"] },
  "message-block": BLOCK_GLYPH,
  person: { circle: { cx: "12", cy: "8", r: "3.5" }, paths: ["M5.5 20a6.5 6.5 0 0 1 13 0"] },
  role: { paths: ["M12 3.5 19 6v6c0 4-3 7-7 8.5C8 19 5 16 5 12V6z", "M9.5 12l1.8 1.8 3.2-3.6"] },
};

/** A kept shape its glyph does not draw: no geometry, and not painted. */
const UNDRAWN = { visibility: "hidden" } as const;

/** The shapes of a glyph, drawn inside the icon's `svg`: the ones it draws, in its order. */
function glyphShapes(glyph: Glyph): ReactNode {
  return (
    <>
      {glyph.circle === undefined ? null : <circle {...glyph.circle} />}
      {glyph.rect === undefined ? null : <rect {...glyph.rect} />}
      {glyph.paths.map((d) => (
        <path d={d} key={d} />
      ))}
    </>
  );
}

/** The shapes of a glyph for a kept icon: always one circle, one rect and two paths, in that
 *  order, each with the glyph's geometry or none (`UNDRAWN`), so a row of another kind changes
 *  attributes and moves no node. With no glyph, none is drawn. */
function keptShapes(glyph: Glyph | undefined): ReactNode {
  const [first, second] = glyph?.paths ?? [];
  return (
    <>
      <circle {...(glyph?.circle ?? UNDRAWN)} />
      <rect {...(glyph?.rect ?? UNDRAWN)} />
      <path {...(first === undefined ? UNDRAWN : { d: first })} />
      <path {...(second === undefined ? UNDRAWN : { d: second })} />
    </>
  );
}

/** A kept icon's `<title>`, its words one Text node it keeps (`useTextLeaf`). React types the
 *  JSX `<title>` as the HTML element even inside an `svg`, where the browser makes an SVG title,
 *  so the ref takes React's type; `useTextLeaf` reads the node as an `Element` alone. */
function KeptTitle({ text }: { text: string }): ReactNode {
  const leaf = useTextLeaf<ComponentRef<"title">>(text);
  return <title ref={leaf} />;
}

/**
 * The glyph each kind of node wears: the search palette's hit icons, now the one set the
 * reference picker's rows carry too, so a comment is drawn the same wherever a reader meets
 * it. The four block kinds share one glyph, each under its own name: a block is a part of the
 * node above it, and a second glyph for a part of an ask would say it is a different sort of
 * thing.
 *
 * The icon is hidden from assistive technology: the row that wears it says in words what kind
 * of thing it is (the picker's heading over its kind's rows, the search palette's kind label).
 * Its `<title>`, the kind's name, is the tooltip a browser shows over it, so a surface with no
 * tooltips (`useTooltips`) draws no `<title>`. The `svg` writes `aria-hidden` out rather than
 * spreading it, because that is what the accessibility rule reads of an `svg` that may draw no
 * `<title>` (`lint/a11y/noSvgWithoutTitle`).
 *
 * `kept` draws the icon of a picker row's slot (`components/kept.tsx`): the same glyph, in shapes
 * and a `<title>` that stay mounted whatever kind the slot's row is, and none while the slot draws
 * no row (`kind` undefined).
 */
export function RefKindIcon(
  props:
    | { readonly kept?: false; readonly kind: RefPickerKind }
    | { readonly kept: true; readonly kind: RefPickerKind | undefined }
): ReactNode {
  const tooltips = useTooltips();
  return (
    <svg
      aria-hidden="true"
      className="size-4 shrink-0"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={1.75}
      viewBox="0 0 24 24"
    >
      {props.kept === true ? (
        <>
          {tooltips ? (
            <KeptTitle text={props.kind === undefined ? "" : REF_PICKER_KIND_NAMES[props.kind]} />
          ) : null}
          {keptShapes(props.kind === undefined ? undefined : GLYPHS[props.kind])}
        </>
      ) : (
        <>
          {tooltips ? <title>{REF_PICKER_KIND_NAMES[props.kind]}</title> : null}
          {glyphShapes(GLYPHS[props.kind])}
        </>
      )}
    </svg>
  );
}
