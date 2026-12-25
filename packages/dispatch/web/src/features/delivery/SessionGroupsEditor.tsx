import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useRef, useState } from "react";

import { api, type WriteBounds, type WriteMethod } from "../../api/client";
import { isLiveQuery } from "../../api/query-refresh";
import type { DeliverySessionGroup, DeliveryTimelineWithMeasures } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { pressOfWrite } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useHoldUntilDrawn } from "../../components/useHoldUntilDrawn";
import { compareTimestamps } from "../../lib/timestamps";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  dismissButtonText,
  inputClasses,
  secondaryButtonCompact,
  secondaryButtonCompactDanger,
  surfaceBg,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { useDialog } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { refusedNote, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";
import { applyDelta } from "./lib/applyDelta";
import { prCount } from "./lib/facets";
import { storedSessionTitle } from "./lib/sessionTitles";

interface GroupChange {
  readonly group?: DeliverySessionGroup;
  readonly made?: string;
  readonly method: WriteMethod;
  readonly run: (bounds: WriteBounds) => Promise<unknown>;
  readonly what: string;
}

interface RenameDraft {
  readonly draft: string | null;
  readonly sent: { readonly over?: DeliverySessionGroup; readonly press: object } | null;
}

const NO_RENAME: RenameDraft = { draft: null, sent: null };

const GROUP_READS = { queryKey: ["delivery", "timeline"] };

function laterGroup(
  held: DeliverySessionGroup,
  other: DeliverySessionGroup | undefined
): DeliverySessionGroup {
  return other !== undefined && compareTimestamps(other.updated_at, held.updated_at) >= 0
    ? other
    : held;
}

function writeGroup(queryClient: QueryClient, group: DeliverySessionGroup): void {
  queryClient.setQueriesData<DeliveryTimelineWithMeasures>(GROUP_READS, (body) => {
    const held = body?.session_groups?.find((each) => each.id === group.id);
    if (body === undefined || held === undefined || laterGroup(held, group) === held) return body;
    return applyDelta(body, {
      changed_at: null,
      counts: {},
      items: { session_groups: { remove: [], upsert: [group] } },
      maps: {},
      revs: {},
      seq: "",
      set: {},
      sub: "",
      type: "delta",
    });
  });
}

function arrivedSince(over: DeliverySessionGroup, group: DeliverySessionGroup): boolean {
  return group.updated_at !== over.updated_at || group.name !== over.name;
}

const sectionLabel = `text-xs tracking-wide uppercase ${textMutedOnSurface}`;
const fieldClass = `h-8 min-w-0 flex-1 rounded border px-2 text-sm ${inputClasses(true)} ${textPrimaryOnSurface}`;

const SESSION_GROUPS_NOT_LOADED = "Couldn't load the session groups.";

function GroupCard({
  group,
  storedTitle,
  selected,
  pending,
  write,
}: {
  group: DeliverySessionGroup;
  storedTitle: (session: string) => string | undefined;
  selected: readonly string[];
  pending: boolean;
  write: (
    change: GroupChange,
    press?: { onError?: () => void; onSuccess?: (answer: unknown) => void }
  ) => void;
}): ReactNode {
  const id = useId();
  const queryClient = useQueryClient();
  const [rename, setRename] = useState<RenameDraft>(NO_RENAME);
  const [landed, setLanded] = useState<DeliverySessionGroup | undefined>(undefined);
  const current = laterGroup(group, landed);
  const text = useAgentText(current.sessions);
  const currentRef = useRef(current);
  currentRef.current = current;
  if (
    rename.draft !== null &&
    (rename.draft === current.name ||
      (rename.sent?.over !== undefined && arrivedSince(rename.sent.over, current)))
  ) {
    setRename(NO_RENAME);
  }
  const name = rename.draft ?? current.name;
  const land = (press: object, renamed: DeliverySessionGroup) => {
    setLanded((before) => (before === undefined ? renamed : laterGroup(before, renamed)));
    setRename((now) => (now.sent?.press === press ? NO_RENAME : now));
  };
  const [drawing, holdUntilDrawn, undrawn] = useHoldUntilDrawn(group.updated_at);
  const held = pending || drawing;
  const send = (change: GroupChange, outcome?: Parameters<typeof write>[1]) => {
    const press = pressOfWrite();
    write(change, {
      onError: outcome?.onError,
      onSuccess: (answer) => {
        holdUntilDrawn(press);
        outcome?.onSuccess?.(answer);
      },
    });
  };
  const addable = selected.filter((session) => !(group.sessions ?? []).includes(session));
  const nothingToRename = name.trim() === "" || name.trim() === current.name;
  return (
    <fieldset aria-label={group.name} className={`grid gap-2 rounded border p-3 ${borderDefault}`}>
      <div className="flex items-center gap-2">
        <label className="sr-only" htmlFor={`${id}-name`}>
          Name
        </label>
        <input
          className={fieldClass}
          id={`${id}-name`}
          onChange={(event) => setRename({ draft: event.target.value, sent: null })}
          value={name}
        />
        <button
          className={secondaryButtonCompact}
          {...heldPress(held || nothingToRename, () => {
            const press = {};
            setRename({ draft: name, sent: { press } });
            send(
              {
                group,
                method: "PATCH",
                run: (bounds) =>
                  api.updateDeliverySessionGroup(group.id, { name: name.trim() }, bounds),
                what: `the rename of the group ${group.name}`,
              },
              {
                onError: () =>
                  setRename((now) => (now.sent?.press === press ? { ...now, sent: null } : now)),
                onSuccess: (answer) => {
                  if (answer === null) {
                    const over = currentRef.current;
                    setRename((now) =>
                      now.sent?.press === press ? { ...now, sent: { over, press } } : now
                    );
                    return;
                  }
                  const renamed = answer as DeliverySessionGroup;
                  writeGroup(queryClient, renamed);
                  land(press, renamed);
                },
              }
            );
          })}
          type="button"
        >
          Rename
        </button>
      </div>
      <CappedGroup
        className="flex flex-wrap gap-1 [&>li]:min-w-0 [&>li]:max-w-full"
        label="sessions"
        list={`Sessions in ${group.name}`}
        name="group-sessions"
      >
        {(group.sessions ?? []).map((session) => (
          <span
            className={`flex min-w-0 max-w-full items-center gap-1 rounded border px-2 py-0.5 text-xs ${borderStrong}`}
            key={session}
          >
            <AgentName sessionId={session} storedTitle={storedTitle(session)} />
            <button
              aria-label={`Remove ${text.sessionText(session, storedTitle(session))}`}
              className={dismissButtonText}
              {...heldPress(held, () =>
                send({
                  group,
                  method: "PATCH",
                  run: (bounds) =>
                    api.updateDeliverySessionGroup(group.id, { remove: [session] }, bounds),
                  what: `the removal of ${text.sessionText(session, storedTitle(session))} from ${group.name}`,
                })
              )}
              type="button"
            >
              ✕
            </button>
          </span>
        ))}
      </CappedGroup>
      <div className="flex gap-2">
        <button
          className={secondaryButtonCompact}
          {...heldPress(held || addable.length === 0, () =>
            send({
              group,
              method: "PATCH",
              run: (bounds) => api.updateDeliverySessionGroup(group.id, { add: addable }, bounds),
              what: `the sessions added to ${group.name}`,
            })
          )}
          type="button"
        >
          Add selected
        </button>
        <button
          className={secondaryButtonCompactDanger}
          {...heldPress(held, () =>
            send({
              group,
              method: "DELETE",
              run: (bounds) => api.deleteDeliverySessionGroup(group.id, bounds),
              what: `the deletion of the group ${group.name}`,
            })
          )}
          type="button"
        >
          Delete group
        </button>
      </div>
      {undrawn === undefined ? null : (
        <QueryError message={`${SESSION_GROUPS_NOT_LOADED} ${undrawn}.`} />
      )}
    </fieldset>
  );
}

export function SessionGroupsEditor({
  onClose,
  groups,
  titles,
  counted = true,
  counts,
}: {
  onClose: () => void;
  groups: readonly DeliverySessionGroup[];
  titles: Readonly<Record<string, string>>;
  counted?: boolean;
  counts: Readonly<Record<string, number>>;
}): ReactNode {
  const id = useId();
  const queryClient = useQueryClient();
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLElement>({ initialFocusRef: closeButtonRef, onClose, open: true });
  const [selected, setSelected] = useState<string[]>([]);
  const [name, setName] = useState("");
  const save = useKeyedWrite({
    inline: true,
    label: (change: GroupChange) => `Session groups: ${change.what}`,
    onSuccess: () => {
      setSelected([]);
      void queryClient.invalidateQueries({
        queryKey: ["delivery"],
        predicate: (query) => !isLiveQuery(query),
      });
    },
    method: (change) => change.method,
    write: (change, bounds) => change.run(bounds),
  });
  const refused = useRefusalOfSubject(
    save,
    ({ group: changed }) =>
      changed === undefined ||
      groups.some((group) => group.id === changed.id && group.name === changed.name)
  )
    ? save.variables
    : undefined;

  const sessions = Object.keys(counts);
  const text = useAgentText(JSON.stringify(sessions));
  const storedTitle = (session: string): string | undefined => storedSessionTitle(titles, session);
  const groupOf = new Map<string, string>();
  for (const group of groups) {
    for (const session of group.sessions ?? []) groupOf.set(session, group.name);
  }
  sessions.sort(
    (a, b) =>
      (counts[b] ?? 0) - (counts[a] ?? 0) ||
      text.sessionText(a, storedTitle(a)).localeCompare(text.sessionText(b, storedTitle(b)))
  );
  const toggle = (session: string) =>
    setSelected((current) =>
      current.includes(session) ? current.filter((s) => s !== session) : [...current, session]
    );
  const create = () =>
    save.mutate(
      {
        made: `The group “${name.trim()}”`,
        method: "POST",
        run: (bounds) =>
          api.createDeliverySessionGroup({ name: name.trim(), sessions: selected }, bounds),
        what: `the new group ${name.trim()}`,
      },
      { onSuccess: () => setName("") }
    );
  const madeUnanswered = save.unanswered?.variables.made;

  return (
    <aside
      aria-labelledby={`${id}-heading`}
      aria-modal="true"
      className={`fixed top-0 right-0 z-30 flex h-full w-[28rem] max-w-full flex-col gap-4 overflow-y-auto border-l p-4 shadow-xl ${borderStrong} ${surfaceBg} ${textPrimaryOnSurface}`}
      ref={dialog.containerRef}
      role="dialog"
    >
      <div className="flex items-start justify-between gap-2">
        <h2 className="text-lg font-semibold" id={`${id}-heading`}>
          Session groups
        </h2>
        <button
          aria-label="Close session groups"
          className={dismissButtonText}
          onClick={onClose}
          ref={closeButtonRef}
          type="button"
        >
          ✕
        </button>
      </div>
      <p className={`text-sm ${textMutedOnSurface}`}>
        A group is one Parent agent: every pull request its sessions wrote first counts under the
        group's name. A session can be in one group.
      </p>

      <section className="grid gap-2">
        <h3 className={sectionLabel} id={`${id}-sessions`}>
          Sessions in this window
        </h3>
        <ul aria-labelledby={`${id}-sessions`} className="grid gap-1">
          {sessions.map((session) => {
            const count = counts[session] ?? 0;
            const inGroup = groupOf.get(session);
            const detail = [counted ? prCount(count) : undefined, inGroup]
              .filter((part) => part !== undefined)
              .join(" · ");
            return (
              <li className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-sm" key={session}>
                <AgentName
                  className="flex min-w-0 flex-1 basis-40 items-center"
                  control={(agentName) => (
                    <label
                      className="flex min-w-0 flex-1 items-center gap-2"
                      title={`${text.sessionShown(session, storedTitle(session))} (${session})`}
                    >
                      <input
                        checked={selected.includes(session)}
                        onChange={() => toggle(session)}
                        type="checkbox"
                      />
                      <span className="min-w-0 truncate">{agentName}</span>
                    </label>
                  )}
                  kind="control"
                  sessionId={session}
                  storedTitle={storedTitle(session)}
                />
                {detail === "" ? null : (
                  <span
                    className={`min-w-0 max-w-full text-xs [overflow-wrap:anywhere] ${textMutedOnSurface}`}
                  >
                    {detail}
                  </span>
                )}
              </li>
            );
          })}
        </ul>
        <div className="flex items-center gap-2">
          <label className="sr-only" htmlFor={`${id}-new-name`}>
            New group name
          </label>
          <input
            className={fieldClass}
            id={`${id}-new-name`}
            onChange={(event) => {
              save.forgetUnanswered();
              setName(event.target.value);
            }}
            placeholder="Group name"
            value={name}
          />
          {}
          <button
            className={secondaryButtonCompact}
            {...heldPress(name.trim() === "" || selected.length === 0 || save.isPending, create)}
            type="button"
          >
            Create group
          </button>
        </div>
        {madeUnanswered === undefined ? null : <LandedWithoutAnswer what={madeUnanswered} />}
      </section>

      {}
      {refused === undefined ? null : (
        <QueryError
          message={
            save.error instanceof SendStoppedError
              ? stoppedWriteNote(refused.what, "saved", {
                  anew: "Making it again sends it as a new write.",
                })
              : refusedNote(`save ${refused.what}`, save.error)
          }
        />
      )}

      {groups.length === 0 ? null : (
        <section className="grid gap-2">
          <h3 className={sectionLabel} id={`${id}-groups`}>
            Groups
          </h3>
          <ul aria-labelledby={`${id}-groups`} className="grid gap-2">
            {groups.map((group) => (
              <li key={group.id}>
                <GroupCard
                  group={group}
                  pending={save.isPending}
                  selected={selected}
                  storedTitle={storedTitle}
                  write={(change, press) => save.mutate(change, press)}
                />
              </li>
            ))}
          </ul>
        </section>
      )}
    </aside>
  );
}
