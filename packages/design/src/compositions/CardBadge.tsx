import type { ComponentPropsWithRef, Ref } from "react";
import { Chip, ChipSize, ChipText, type ChipTone } from "../ui/Chip";
import { PaletteScope } from "../ui/PaletteScope";
import type { Palette } from "./card-head-data";

export interface CardBadgeValue {
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>> | undefined;
  readonly name?: string | undefined;
  readonly press?:
    | (Pick<
        ComponentPropsWithRef<"button">,
        "aria-expanded" | "aria-haspopup" | "onClick" | "ref"
      > & { readonly "aria-disabled"?: true | undefined; readonly hint: string })
    | undefined;
  readonly tone: ChipTone;
}

export function CardBadge({
  badge: { label, marks, name, press, tone },
  palette,
}: {
  readonly badge: CardBadgeValue;
  readonly palette?: Palette;
}) {
  if (press === undefined) {
    return (
      <span
        {...marks}
        aria-label={name}
        className="inline-flex shrink-0 animate-pulse"
        role="status"
      >
        <PaletteScope name={palette ?? null}>
          <ChipText label={label} size="page" tone={tone} />
        </PaletteScope>
      </span>
    );
  }
  const { hint, ...button } = press;
  return (
    <PaletteScope name={palette ?? null}>
      <Chip
        {...button}
        {...marks}
        aria-description={hint}
        label={label}
        size="page"
        title={hint}
        tone={tone}
      />
    </PaletteScope>
  );
}

export function CardBadgeSizes({
  box,
  ref,
  words,
}: {
  readonly box: string;
  readonly ref?: Ref<HTMLSpanElement> | undefined;
  readonly words: readonly string[];
}) {
  return (
    <span
      aria-hidden="true"
      className="invisible grid w-max *:col-start-1 *:row-start-1"
      inert
      ref={ref}
    >
      {words.map((label) => (
        <span className={box} key={label}>
          <ChipSize label={label} />
        </span>
      ))}
    </span>
  );
}
