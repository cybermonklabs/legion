import type { ReactNode } from "react";
import { Icon } from "./Icon";
import { PICKER_TRIGGER } from "./list-row";
import { useTooltipsOn } from "./TooltipsOff";

const WRAPS = "h-auto! min-h-9 py-1 md:min-h-7";

export function usePickerLook(): string {
  return useTooltipsOn() ? PICKER_TRIGGER : `${PICKER_TRIGGER} ${WRAPS}`;
}

export function PickerFace({
  children,
  wordsId,
  wordsTitle,
}: {
  readonly children: ReactNode;
  readonly wordsId?: string | undefined;
  readonly wordsTitle?: string | undefined;
}) {
  const cut = useTooltipsOn();
  return (
    <>
      <span
        className={`relative min-w-0 grow ${cut ? "truncate" : "wrap-anywhere"}`}
        id={wordsId}
        title={cut ? wordsTitle : undefined}
      >
        {children}
      </span>
      <Icon name="chevron-down" />
    </>
  );
}
