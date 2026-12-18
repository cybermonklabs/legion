import { type ReactNode, useSyncExternalStore } from "react";

import { focusableIn } from "../../components/focus-place";
import {
  dangerText,
  secondaryButtonCompact,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { discardWrite } from "./discard-write";
import { endedUnconfirmedWithoutReload } from "./keyed-write";
import { shownWhenUnsent } from "./shown-writes";
import {
  type UnreadableWrite,
  useWriteSelection,
  useWrites,
  type Write,
  type Writes,
} from "./write-store";
import {
  DISCARD_LABEL,
  notConfirmedRowText,
  storageRefusedNote,
  UNREADABLE_KEEP_LABEL,
} from "./write-words";

/** The writes a signed-out page still shows. A read mark appears only if storage refused it. */
function keptWrites(rows: readonly Write[]): readonly Write[] {
  return rows.filter((row) => row.login !== undefined && shownWhenUnsent(row));
}

export function useUnreadableWrites(writes: Writes): readonly UnreadableWrite[] {
  return useSyncExternalStore(writes.subscribe, writes.unreadable);
}

/** Both lists give an unreadable entry the same label and controls. Its storage slot is used
 *  only to discard it, never to name the row. */
export function UnreadableWriteContents({
  item,
  writes,
}: {
  item: UnreadableWrite;
  writes: Writes;
}): ReactNode {
  return (
    <>
      <span className={`min-w-0 flex-1 ${textSecondaryOnSurface}`}>
        {item.label ?? UNREADABLE_KEEP_LABEL}
      </span>
      {item.reloadable ? (
        <button
          className={secondaryButtonCompact}
          onClick={() => window.location.reload()}
          type="button"
        >
          Reload
        </button>
      ) : null}
      <button
        className={secondaryButtonCompact}
        onClick={() => writes.discardUnreadable(item.storageKey)}
        type="button"
      >
        Discard
      </button>
    </>
  );
}

/** Where focus goes when a Discard takes its button off the page: the next Discard button in the
 *  list (else the one before it), and once none is left, the next control after the list or the
 *  sign-in page's link before it (`SignInPage` in `app.tsx`), so a keyboard reader does not land
 *  on the page body. */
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

/**
 * What a lapsed session keeps, on the sign-in page: the person's writes by name, under the login
 * whose sign-in takes them up again (`Writes.signedIn`), so they see what waits for them; one
 * Dispatch refused, or one that ended without its verdict, says so and offers Discard, since only
 * they can drop it. An unreadable entry whose owner is unknown shows no login or original label.
 * Nothing while the page keeps none, as on a fresh signed-out page or after a sign-out.
 */
export function KeptWrites(): ReactNode {
  const writes = useWrites();
  const rows = useWriteSelection("kept-while-signed-out", keptWrites);
  const unreadable = useUnreadableWrites(writes);
  if (rows.length === 0 && unreadable.length === 0) return null;
  const logins = new Set<string | undefined>();
  for (const row of rows) logins.add(row.login);
  for (const item of unreadable) logins.add(item.login);
  return (
    <section aria-label="Kept changes" className="mt-6 space-y-3 text-sm">
      {Array.from(logins, (login) => {
        const ownRows = rows.filter((row) => row.login === login);
        const ownUnreadable = unreadable.filter((item) => item.login === login);
        return (
          <div key={login === undefined ? "ownerless" : `login:${login}`}>
            {login === undefined ? null : (
              <p className={textSecondaryOnSurface}>
                {ownUnreadable.length > 0 || ownRows.some((row) => row.storageRefused)
                  ? `Changes for ${login}:`
                  : `Kept until you sign in again as ${login}:`}
              </p>
            )}
            <ul className="mt-2 space-y-1">
              {ownRows.map((row) => (
                <li
                  className="flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1"
                  data-kept-write={row.id}
                  key={row.id}
                >
                  <span className={`min-w-0 flex-1 ${row.status === "refused" ? dangerText : ""}`}>
                    {/* One that ended without Dispatch's verdict after a request of it went
                        out, or may have - stopped, interrupted by a reload after its request
                        went out, or its key run out - may have landed: the sign-in page offers
                        Discard and no Retry, so the row shows `notConfirmedRowText` alone,
                        with no retry sentence. Dispatch's refusal, an error, and a write a
                        reload interrupted before anything of it went out were not saved. */}
                    {row.status !== "refused"
                      ? row.label
                      : endedUnconfirmedWithoutReload(row.refusal)
                        ? notConfirmedRowText(row.label, row.made)
                        : `${row.label} — Not saved`}
                    {row.storageRefused
                      ? `${
                          row.status !== "refused"
                            ? " — "
                            : endedUnconfirmedWithoutReload(row.refusal)
                              ? " "
                              : ". "
                        }${storageRefusedNote(row.what, false)}`
                      : null}
                  </span>
                  {row.status === "refused" ? (
                    <button
                      className={secondaryButtonCompact}
                      onClick={(event) => {
                        const button = event.currentTarget;
                        // The focus goes on only after a key pressed the button. Chromium focuses
                        // a button that the pointer presses and draws it no focus ring, so a
                        // hand-off would put the focus, unseen, on the next row's Discard, and the
                        // next Space or Enter would discard that write too (`usePanelFocusReturn`
                        // in `PendingWritesIndicator.tsx`).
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
                  ) : null}
                </li>
              ))}
              {ownUnreadable.map((item) => (
                <li
                  className="flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1"
                  key={`unreadable:${item.id}`}
                >
                  <UnreadableWriteContents item={item} writes={writes} />
                </li>
              ))}
            </ul>
          </div>
        );
      })}
    </section>
  );
}
