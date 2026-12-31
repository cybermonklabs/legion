import { Button } from "@legion/design/ui";
import { type ReactNode, useEffect, useId, useLayoutEffect, useRef, useState } from "react";

import { loadPanelParts } from "../../components/panel-parts-store";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  dangerText,
  inputClasses,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";
import { useCloseOnNavigation, useDialog } from "./useDialog";

export function EarlyDialog({
  field,
  name,
  onClose,
  onType,
  typed,
}: {
  field: string;
  name: string;
  onClose: () => void;
  onType: (typed: string) => void;
  typed: string;
}): ReactNode {
  const fieldRef = useRef<HTMLInputElement>(null);
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: fieldRef, onClose, open: true });
  useCloseOnNavigation(true, onClose);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let waiting = true;
    loadPanelParts().catch(() => {
      if (waiting) setFailed(true);
    });
    return () => {
      waiting = false;
    };
  }, []);
  const fieldId = useId();
  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onClose} />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        <div
          aria-label={name}
          aria-modal="true"
          className={`pointer-events-auto w-full space-y-3 border p-4 shadow-2xl xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>{name}</h2>
          {failed ? (
            <NotOpened name={name} onClose={onClose} />
          ) : (
            <>
              <label className="sr-only" htmlFor={fieldId}>
                {field}
              </label>
              <input
                className={`block min-h-11 w-full rounded-lg border px-3 py-2 text-sm outline-none ${inputClasses(true)}`}
                id={fieldId}
                onChange={(event) => onType(event.target.value)}
                ref={fieldRef}
                type="text"
                value={typed}
              />
              <p className={`text-sm ${textMutedOnSurface}`} role="status">
                Loading…
              </p>
            </>
          )}
        </div>
      </div>
    </>
  );
}

function NotOpened({ name, onClose }: { name: string; onClose: () => void }): ReactNode {
  const reload = usePersonReload();
  const close = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => close.current?.focus(), []);
  return (
    <>
      <p className={`text-sm ${textPrimaryOnSurface}`} role="alert">
        Could not open {name}.
      </p>
      {reload.held ? (
        <p className={`text-sm ${dangerText}`} role="status">
          {UNSAVED_HOLD_WORDS}
        </p>
      ) : null}
      <div className="flex items-center justify-end gap-2">
        <Button onClick={onClose} ref={close}>
          Close
        </Button>
        <Button onClick={reload.press}>Reload</Button>
      </div>
    </>
  );
}
