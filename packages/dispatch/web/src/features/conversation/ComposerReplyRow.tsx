import { IconButton, PaletteScope } from "@legion/design/ui";
import { type ReactElement, type RefObject, useRef } from "react";

import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import type { TONES } from "./composer-look";
import type { MentionFieldHandle } from "./MentionField";

export function ComposerReplyRow({
  cancelReply,
  children,
  field,
  palette,
  sending,
  standing,
}: {
  readonly cancelReply: () => void;
  readonly children: ReactElement | false;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly palette: keyof typeof TONES;
  readonly sending: boolean;
  readonly standing: boolean;
}): ReactElement | null {
  const cancelled = useRef(false);
  const cancelLeft = useFocusHandOff(() => field.current?.textarea(), cancelled);
  if (children === false) return null;
  return (
    <div
      className={`flex items-center gap-1 ${standing ? "" : "any-pointer-coarse:min-h-11 xl:any-pointer-coarse:gap-3"}`}
    >
      {children}
      {}
      {standing ? null : (
        <PaletteScope name={palette === "page" ? "page" : null}>
          <IconButton
            icon="close"
            label="Cancel reply"
            onClick={() => {
              cancelled.current = true;
              cancelReply();
            }}
            pending={sending}
            ref={cancelLeft}
          />
        </PaletteScope>
      )}
    </div>
  );
}
