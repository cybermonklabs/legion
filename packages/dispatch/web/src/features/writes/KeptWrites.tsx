import type { ReactNode } from "react";

import { focusableIn } from "../../components/focus-place";
import {
  dangerText,
  secondaryButtonCompact,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { discardWrite } from "./discard-write";
import { SendInterruptedError, SendStoppedError } from "./keyed-write";
import { EVERY_WRITE } from "./write-groups";
import { earlierNote, useWriteSelection, useWrites, type Write } from "./write-store";
import { DISCARD_LABEL, notConfirmedRowText, withEarlierNote } from "./write-words";

function keptWrites(rows: readonly Write[]): readonly Write[] {
  return rows.filter(
    (row) => row.login !== undefined && row.presentation !== "quiet" && row.status !== "made"
  );
}

function nextControlAfterDiscard(button: HTMLButtonElement): HTMLElement | null {
  const section = button.closest("section");
  if (section === null) return null;
  const buttons = [...section.querySelectorAll<HTMLButtonElement>("button")];
  const index = buttons.indexOf(button);
  const sibling = buttons[index + 1] ?? buttons[index - 1];
  if (sibling !== undefined) return sibling;
  const scope = section.parentElement?.closest("main") ?? section.parentElement;
  if (scope === null) return null;
  const controls = focusableIn(scope).filter((control) => !section.contains(control));
  const after = controls.find(
    (control) => (section.compareDocumentPosition(control) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
  );
  return after ?? controls.at(-1) ?? null;
}

export function KeptWrites(): ReactNode {
  const writes = useWrites();
  const rows = useWriteSelection("kept-while-signed-out", [EVERY_WRITE], keptWrites);
  if (rows.length === 0) return null;
  const logins = [...new Set(rows.map((row) => row.login))];
  return (
    <section aria-label="Kept changes" className="mt-6 space-y-3 text-sm">
      {logins.map((login) => (
        <div key={login}>
          <p className={textSecondaryOnSurface}>Kept until you sign in again as {login}:</p>
          <ul className="mt-2 space-y-1">
            {rows
              .filter((row) => row.login === login)
              .map((row) => (
                <li
                  className="flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1"
                  data-kept-write={row.id}
                  key={row.id}
                >
                  {row.status === "refused" ? (
                    <>
                      <span className={`min-w-0 flex-1 ${dangerText}`}>
                        {}
                        {row.refusal instanceof SendStoppedError &&
                        !(row.refusal instanceof SendInterruptedError)
                          ? notConfirmedRowText(row.label, row.made)
                          : withEarlierNote(`${row.label} — Not saved`, earlierNote(row))}
                      </span>
                      <button
                        className={secondaryButtonCompact}
                        onClick={(event) => {
                          const button = event.currentTarget;
                          const next =
                            document.activeElement === button && button.matches(":focus-visible")
                              ? nextControlAfterDiscard(button)
                              : null;
                          if (discardWrite(writes, row)) next?.focus({ preventScroll: true });
                        }}
                        type="button"
                      >
                        {DISCARD_LABEL}
                      </button>
                    </>
                  ) : (
                    <span className="min-w-0 flex-1">{row.label}</span>
                  )}
                </li>
              ))}
          </ul>
        </div>
      ))}
    </section>
  );
}
