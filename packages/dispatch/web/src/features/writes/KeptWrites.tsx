import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import { focusableIn } from "../../components/focus-place";
import {
  dangerText,
  pressClearance,
  pressClearanceStack,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { discardWrite } from "./discard-write";
import { endedWithoutVerdict, SendInterruptedError } from "./keyed-write";
import { EVERY_WRITE } from "./write-groups";
import { useWriteSelection, useWrites, type Write } from "./write-store";
import { DISCARD_LABEL, notConfirmedRowText } from "./write-words";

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

function loginsOf(rows: readonly Write[]): readonly (string | undefined)[] {
  return [...new Set(rows.map((row) => row.login))];
}

function WriteList({
  id,
  name,
  rows,
  words,
}: {
  readonly id?: string;
  readonly name: string;
  readonly rows: readonly Write[];
  readonly words: (login: string | undefined) => string;
}): ReactNode {
  const writes = useWrites();
  if (rows.length === 0) return null;
  return (
    <section aria-label={name} className="mt-6 space-y-3 text-sm">
      {loginsOf(rows).map((login) => (
        <div key={login}>
          <p className={textSecondaryOnSurface} id={id === undefined ? undefined : `${id}${login}`}>
            {words(login)}
          </p>
          <ul className={`mt-2 space-y-1 ${pressClearanceStack}`}>
            {rows
              .filter((row) => row.login === login)
              .map((row) => (
                <li
                  className={`flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1 ${pressClearance}`}
                  data-kept-write={row.id}
                  key={row.id}
                >
                  {row.status === "refused" ? (
                    <>
                      <span className={`min-w-0 flex-1 ${dangerText}`}>
                        {}
                        {endedWithoutVerdict(row.refusal) &&
                        !(row.refusal instanceof SendInterruptedError)
                          ? notConfirmedRowText(row.label, row.made)
                          : `${row.label} — Not saved`}
                      </span>
                      <Button
                        onClick={(event) => {
                          const button = event.currentTarget;
                          const next =
                            document.activeElement === button && button.matches(":focus-visible")
                              ? nextControlAfterDiscard(button)
                              : null;
                          if (discardWrite(writes, row)) next?.focus({ preventScroll: true });
                        }}
                        variant="secondary-compact"
                      >
                        {DISCARD_LABEL}
                      </Button>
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

export function KeptWrites({
  children,
}: {
  readonly children?: (describedBy: string | undefined) => ReactNode;
}): ReactNode {
  const id = useId();
  const rows = useWriteSelection("kept-while-signed-out", [EVERY_WRITE], keptWrites);
  const dropped = rows.filter((row) => !row.stored);
  const wordsIds = loginsOf(dropped).map((login) => `${id}${login}`);
  return (
    <>
      {children?.(wordsIds.length === 0 ? undefined : wordsIds.join(" "))}
      <WriteList
        id={id}
        name="Changes not kept"
        rows={dropped}
        words={(login) =>
          `Leaving this page drops this. Check it after you sign in as ${login}, and do it again if needed:`
        }
      />
      <WriteList
        name="Kept changes"
        rows={rows.filter((row) => row.stored)}
        words={(login) => `Kept until you sign in again as ${login}:`}
      />
    </>
  );
}
