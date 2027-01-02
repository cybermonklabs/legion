import type { ReactNode, RefObject } from "react";
import { PaletteScope } from "../ui/PaletteScope";
import { PickerTrigger } from "../ui/PickerTrigger";
import type { CardHeaderList, CardHeaderMarks, CardHeaderProps, Palette } from "./card-head-data";

export type MovedPart = "issue" | "mark";

export interface Drawn extends CardHeaderProps {
  readonly compactKind: boolean;
  readonly marks: CardHeaderMarks;
  readonly moved: RefObject<MovedPart | null>;
  readonly phone: boolean;
  readonly stacked: boolean;
}

export const HEIGHT = "h-7 pointer-coarse:h-9";
export const MUTED = "text-page-muted";

export function ListButton({
  children,
  list: { button, name, nameId, shownId },
  palette,
}: {
  readonly children: ReactNode;
  readonly list: CardHeaderList;
  readonly palette: Palette;
}) {
  return (
    <PaletteScope name={palette ?? null}>
      <span hidden id={nameId}>
        {name}
      </span>
      <PickerTrigger {...button} look="head" wordsId={shownId}>
        {children}
      </PickerTrigger>
    </PaletteScope>
  );
}
