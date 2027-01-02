import { Button, DisclosureButton } from "@legion/design/ui";
import {
  type KeyboardEvent,
  type ReactNode,
  type Ref,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useLocation } from "react-router-dom";

import { SearchBox } from "../../components/SearchBox";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  CHORD_TIMEOUT_MS,
  comboOf,
  KeymapPersonContext,
  type KeymapScope,
  keyTokens,
} from "../../hooks/keymap";
import {
  type CatalogueEntry,
  catalogueEntry,
  KEYMAP_ACTIONS,
  type KeymapActionId,
  keepsOwnKeys,
  type PersonKeys,
} from "../../hooks/keymap-catalogue";
import { noticeLines, refusalOf } from "../../hooks/keymap-refusal";
import { SCOPE_LABELS, SCOPE_ORDER, SHORTCUTS_SECTION_ID } from "../../hooks/keymap-scopes";
import { successText, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { KeyHints } from "../shell/KeyHints";

interface ListedAction {
  readonly action: KeymapActionId;
  readonly entry: CatalogueEntry;
  readonly keys: readonly string[];
  readonly changed: boolean;
  readonly notices: readonly string[];
}

interface Recording {
  readonly action: KeymapActionId;
  readonly replacing: number | undefined;
  readonly first: string | undefined;
  readonly refusal: string | undefined;
}

interface RefusedReset {
  readonly action: KeymapActionId;
  readonly message: string;
  readonly personKeys: PersonKeys;
}

const LISTED_ORDER: readonly KeymapScope[] = [
  "global",
  ...SCOPE_ORDER.filter((scope) => scope !== "global" && scope !== "issue" && scope !== "tree"),
];

function spoken(key: string): string {
  return keyTokens(key).join(" then ");
}

function RecorderButton({
  active,
  children,
  label,
  onKeyDown,
  onLeave,
  onStart,
  ref,
  refusalId,
}: {
  active: Recording | undefined;
  children: string;
  label?: string;
  onKeyDown: (event: KeyboardEvent<HTMLButtonElement>) => void;
  onLeave: () => void;
  onStart: (from: HTMLButtonElement) => void;
  ref?: Ref<HTMLButtonElement>;
  refusalId: string;
}): ReactNode {
  return (
    <Button
      aria-describedby={active?.refusal === undefined ? undefined : refusalId}
      aria-label={active === undefined ? label : undefined}
      onBlur={active === undefined ? undefined : onLeave}
      onClick={(event) => {
        if (active === undefined) onStart(event.currentTarget);
      }}
      onKeyDown={active === undefined ? undefined : onKeyDown}
      ref={ref}
      type="button"
      variant={active === undefined ? "ghost" : "secondary"}
    >
      {active === undefined
        ? children
        : active.first === undefined
          ? "Press the new key"
          : `${spoken(active.first)} then …`}
    </Button>
  );
}

export function KeyboardShortcutsSection(): ReactNode {
  const { change: changeKeys, login, personKeys, resetAll } = useContext(KeymapPersonContext);
  const location = useLocation();
  const [filter, setFilter] = useState("");
  const [recording, setRecording] = useState<Recording>();
  const [refusedReset, setRefusedReset] = useState<RefusedReset>();
  const [openGroups, setOpenGroups] = useState<ReadonlySet<KeymapScope>>(() => new Set());
  const recordingRef = useRef<Recording | undefined>(undefined);
  const personKeysRef = useRef(personKeys);
  personKeysRef.current = personKeys;
  const timer = useRef<number | undefined>(undefined);
  const addButtons = useRef(new Map<KeymapActionId, HTMLButtonElement>());
  const keyButtons = useRef(new Map<string, HTMLButtonElement>());
  const replaced = useRef<string | undefined>(undefined);
  const sectionRef = useRef<HTMLElement>(null);

  const listed = useMemo(
    () =>
      KEYMAP_ACTIONS.filter((action) => LISTED_ORDER.includes(catalogueEntry(action).scope)).map(
        (action): ListedAction => {
          const entry = catalogueEntry(action);
          const keys = personKeys[action] ?? entry.keys;
          const verdict = keys.length === 0 ? undefined : refusalOf(action, keys, personKeys);
          return {
            action,
            changed: personKeys[action] !== undefined,
            entry,
            keys,
            notices: verdict?.kind === "accepted" ? noticeLines(action, verdict.notices) : [],
          };
        }
      ),
    [personKeys]
  );

  useEffect(() => {
    if (location.hash !== `#${SHORTCUTS_SECTION_ID}`) return;
    const frame = window.requestAnimationFrame(() => {
      sectionRef.current?.focus({ preventScroll: true });
    });
    return () => window.cancelAnimationFrame(frame);
  }, [location]);

  useEffect(() => () => window.clearTimeout(timer.current), []);

  useLayoutEffect(() => {
    if (replaced.current === undefined) return;
    const button = keyButtons.current.get(replaced.current);
    if (button === undefined) return;
    replaced.current = undefined;
    button.focus();
  });

  const record = (next: Recording | undefined) => {
    recordingRef.current = next;
    setRecording(next);
  };
  const stopTimer = () => {
    window.clearTimeout(timer.current);
    timer.current = undefined;
  };
  const cancel = () => {
    stopTimer();
    record(undefined);
  };
  const start = (action: KeymapActionId, replacing: number | undefined, from: HTMLElement) => {
    stopTimer();
    setRefusedReset(undefined);
    record({ action, first: undefined, refusal: undefined, replacing });
    from.focus();
  };

  const finish = (key: string) => {
    const current = recordingRef.current;
    if (current === undefined || login === undefined) return;
    const keys = personKeysRef.current[current.action] ?? catalogueEntry(current.action).keys;
    const next =
      current.replacing === undefined
        ? [...keys, key]
        : keys.map((held, index) => (index === current.replacing ? key : held));
    const verdict = refusalOf(current.action, next, personKeysRef.current);
    if (verdict.kind === "refused") {
      record({ ...current, first: undefined, refusal: verdict.message });
      return;
    }
    record(undefined);
    if (current.replacing !== undefined) replaced.current = `${current.action} ${key}`;
    changeKeys(current.action, next);
  };

  const leave = () => {
    const first = recordingRef.current?.first;
    stopTimer();
    if (first !== undefined) finish(first);
    if (recordingRef.current !== undefined) cancel();
  };

  const onRecorderKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    const current = recordingRef.current;
    if (current === undefined || event.key === "Tab") return;
    event.preventDefault();
    event.stopPropagation();
    if (inputMethodKey(event.nativeEvent) || event.repeat) return;
    if (event.key === "Escape") {
      cancel();
      return;
    }
    const press = comboOf(event.nativeEvent);
    if (press === null) return;
    if (current.first === undefined) {
      record({ ...current, first: press, refusal: undefined });
      timer.current = window.setTimeout(() => {
        timer.current = undefined;
        finish(press);
      }, CHORD_TIMEOUT_MS);
      return;
    }
    stopTimer();
    finish(`${current.first} ${press}`);
  };

  const change = (action: KeymapActionId, keys: readonly string[] | undefined) => {
    if (login === undefined) return;
    cancel();
    changeKeys(action, keys);
    addButtons.current.get(action)?.focus();
  };

  const reset = (action: KeymapActionId) => {
    if (login === undefined) return;
    const current = personKeysRef.current;
    const verdict = refusalOf(action, catalogueEntry(action).keys, current);
    if (verdict.kind === "accepted") {
      change(action, undefined);
      return;
    }
    cancel();
    setRefusedReset({
      action,
      message: `Reset is refused: ${verdict.message}${verdict.other === undefined ? "" : " Change that action's keys first."}`,
      personKeys: current,
    });
  };

  const toggleGroup = (scope: KeymapScope) => {
    const current = recordingRef.current;
    if (
      openGroups.has(scope) &&
      current !== undefined &&
      catalogueEntry(current.action).scope === scope
    ) {
      leave();
    }
    setOpenGroups((groups) => {
      const next = new Set(groups);
      if (!next.delete(scope)) next.add(scope);
      return next;
    });
  };

  const needle = filter.trim().toLowerCase();
  const shown =
    needle === ""
      ? listed
      : listed.filter(({ entry, keys }) =>
          [entry.label, ...[...keys, ...(entry.fixedKeys ?? [])].map(spoken)]
            .join(" ")
            .toLowerCase()
            .includes(needle)
        );

  return (
    <section
      aria-labelledby={`${SHORTCUTS_SECTION_ID}-heading`}
      className="scroll-mt-4 outline-none"
      id={SHORTCUTS_SECTION_ID}
      ref={sectionRef}
      tabIndex={-1}
    >
      <h2
        className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
        id={`${SHORTCUTS_SECTION_ID}-heading`}
      >
        Keyboard shortcuts
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        Your keys are kept in this browser, and every open tab uses them at once.
        {login === undefined ? " Sign in to change them." : null}
      </p>
      <div className="mt-3 flex items-center gap-2">
        <div className="min-w-0 flex-1">
          <SearchBox
            label="Filter actions"
            onChange={setFilter}
            placeholder="Filter actions"
            value={filter}
          />
        </div>
        {login === undefined ? null : (
          <Button
            onClick={() => {
              cancel();
              setRefusedReset(undefined);
              resetAll();
            }}
            variant="secondary"
          >
            Reset all
          </Button>
        )}
      </div>
      {shown.length === 0 ? (
        <p className={`mt-3 text-sm ${textMutedOnCanvas}`}>No actions match</p>
      ) : null}
      {LISTED_ORDER.filter((scope) => shown.some(({ entry }) => entry.scope === scope)).map(
        (scope) => {
          const rows = shown.filter(({ entry }) => entry.scope === scope);
          const open = needle !== "" || openGroups.has(scope);
          return (
            <section aria-label={SCOPE_LABELS[scope]} className="mt-4" key={scope}>
              <h3 className={`text-xs font-semibold ${textMutedOnCanvas}`}>
                {needle === "" ? (
                  <DisclosureButton dense onClick={() => toggleGroup(scope)} open={open}>
                    {`${SCOPE_LABELS[scope]} (${rows.length})`}
                  </DisclosureButton>
                ) : (
                  SCOPE_LABELS[scope]
                )}
              </h3>
              {open ? (
                <ul className="mt-1">
                  {rows.map(({ action, changed, entry, keys, notices }) => {
                    const fixed = entry.fixedKeys ?? [];
                    const changeable = login !== undefined && !keepsOwnKeys(entry);
                    const ours = recording?.action === action ? recording : undefined;
                    const resetRefusal =
                      refusedReset?.action === action && refusedReset.personKeys === personKeys
                        ? refusedReset.message
                        : undefined;
                    const refusalId = `${SHORTCUTS_SECTION_ID}-${action}-refusal`;
                    const refusal =
                      ours?.refusal === undefined
                        ? resetRefusal
                        : `${ours.refusal} Press another key.`;
                    const resetRefused = ours?.refusal === undefined && resetRefusal !== undefined;
                    return (
                      <li
                        aria-labelledby={`${SHORTCUTS_SECTION_ID}-${action}`}
                        className={`flex flex-wrap items-center gap-x-4 gap-y-1 border-t py-1 text-sm ${borderDefault}`}
                        data-changed={changed ? "true" : undefined}
                        data-keymap-action={action}
                        key={action}
                      >
                        <div className="min-w-0 flex-1 basis-full break-words sm:basis-56">
                          <span
                            className={textPrimaryOnCanvas}
                            id={`${SHORTCUTS_SECTION_ID}-${action}`}
                          >
                            {entry.label}
                          </span>
                          {changed ? (
                            <span className={`ml-2 text-xs font-semibold ${successText}`}>
                              {entry.keys.length === 0
                                ? "Added"
                                : `Changed from ${entry.keys.map(spoken).join(" or ")}`}
                            </span>
                          ) : null}
                          {notices.map((notice) => (
                            <p className={`text-xs ${textSecondaryOnCanvas}`} key={notice}>
                              {notice}
                            </p>
                          ))}
                          {refusal === undefined ? null : (
                            <p className={`text-xs ${dangerText}`} id={refusalId} role="alert">
                              {refusal}
                            </p>
                          )}
                        </div>
                        <div className="flex min-w-0 flex-wrap items-center gap-2">
                          {keys.map((key, index) => {
                            if (!changeable) return <KeyHints key={key} keys={[key]} />;
                            const changing = ours?.replacing === index ? ours : undefined;
                            return (
                              <span className="inline-flex items-center" key={key}>
                                <RecorderButton
                                  active={changing}
                                  label={`Change ${spoken(key)}`}
                                  onKeyDown={onRecorderKeyDown}
                                  onLeave={leave}
                                  onStart={(from) => start(action, index, from)}
                                  ref={(element) => {
                                    if (element === null)
                                      keyButtons.current.delete(`${action} ${key}`);
                                    else keyButtons.current.set(`${action} ${key}`, element);
                                  }}
                                  refusalId={refusalId}
                                >
                                  {spoken(key)}
                                </RecorderButton>
                                {changing === undefined ? (
                                  <Button
                                    aria-label={`Remove ${spoken(key)}`}
                                    onClick={() =>
                                      change(
                                        action,
                                        keys.filter((_, other) => other !== index)
                                      )
                                    }
                                    type="button"
                                    variant="ghost"
                                  >
                                    ×
                                  </Button>
                                ) : null}
                              </span>
                            );
                          })}
                          {fixed.map((key) => (
                            <KeyHints key={key} keys={[key]} />
                          ))}
                          {keys.length === 0 && fixed.length === 0 ? (
                            <span className={`italic ${textMutedOnCanvas}`}>No key</span>
                          ) : null}
                        </div>
                        <div className="ml-auto flex items-center gap-3">
                          {changeable ? (
                            <RecorderButton
                              active={ours?.replacing === undefined ? ours : undefined}
                              onKeyDown={onRecorderKeyDown}
                              onLeave={leave}
                              onStart={(from) => start(action, undefined, from)}
                              ref={(element) => {
                                if (element === null) addButtons.current.delete(action);
                                else addButtons.current.set(action, element);
                              }}
                              refusalId={refusalId}
                            >
                              Add key
                            </RecorderButton>
                          ) : null}
                          {login !== undefined && !changeable ? (
                            <span className={`text-xs italic ${textMutedOnCanvas}`}>Fixed</span>
                          ) : null}
                          {changeable && changed ? (
                            <Button
                              aria-describedby={resetRefused ? refusalId : undefined}
                              onClick={() => reset(action)}
                              type="button"
                              variant="ghost"
                            >
                              Reset
                            </Button>
                          ) : null}
                        </div>
                      </li>
                    );
                  })}
                </ul>
              ) : null}
            </section>
          );
        }
      )}
    </section>
  );
}
