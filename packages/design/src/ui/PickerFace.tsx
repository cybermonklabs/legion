import type { ReactNode } from "react";
import { Icon } from "./Icon";
import { PICKER_TRIGGER } from "./list-row";
import { useTooltipsOn } from "./TooltipsOff";

const WRAPS = "h-auto! min-h-9 py-1 md:min-h-7";

export type PickerSizing = "fill" | "content";

export function usePickerLook(sizing: PickerSizing): string {
  const look = `${PICKER_TRIGGER} ${sizing === "fill" ? "w-full" : "max-w-full"}`;
  return useTooltipsOn() ? look : `${look} ${WRAPS}`;
}

export function PickerFace({
  children,
  wordsId,
  wordsLook = "",
  wordsTitle,
}: {
  readonly children: ReactNode;
  readonly wordsId?: string | undefined;
  readonly wordsLook?: string | undefined;
  readonly wordsTitle?: string | undefined;
}) {
  const cut = useTooltipsOn();
  return (
    <>
      <span
        className={`relative min-w-0 grow ${cut ? "truncate" : "wrap-anywhere"} ${wordsLook}`}
        id={wordsId}
        title={cut ? wordsTitle : undefined}
      >
        {children}
      </span>
      <Icon name="chevron-down" />
    </>
  );
}
