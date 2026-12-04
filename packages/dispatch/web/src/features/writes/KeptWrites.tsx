import { type ReactNode, useSyncExternalStore } from "react";

import {
  dangerText,
  secondaryButtonCompact,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { shownWhenUnsent } from "./shown-writes";
import {
  type UnreadableWrite,
  useWriteSelection,
  useWrites,
  type Write,
  type Writes,
} from "./write-store";
import { storageRefusedNote, UNREADABLE_KEEP_LABEL } from "./write-words";

/** The writes a signed-out page still shows. A read mark appears only if storage refused it. */
function keptWrites(rows: readonly Write[]): readonly Write[] {
  return rows.filter((row) => row.login !== undefined && shownWhenUnsent(row));
}

const NO_UNREADABLE: readonly UnreadableWrite[] = Object.freeze([]);
const emptyUnreadable = () => NO_UNREADABLE;

export function useUnreadableWrites(writes: Writes): readonly UnreadableWrite[] {
  return useSyncExternalStore(writes.subscribe, writes.unreadable ?? emptyUnreadable);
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

/**
 * The sign-in page of a lapse names the writes by login, with no login or original label shown
 * for an unreadable entry whose owner is unknown. It is empty on a fresh signed-out page.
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
                    {row.label}
                    {row.status === "refused" ? " — Not saved" : null}
                    {row.storageRefused
                      ? `${row.status === "refused" ? ". " : " — "}${storageRefusedNote(row.what, false)}`
                      : null}
                  </span>
                  {row.status === "refused" ? (
                    <button
                      className={secondaryButtonCompact}
                      onClick={() => writes.discard(row.id)}
                      type="button"
                    >
                      Discard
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
