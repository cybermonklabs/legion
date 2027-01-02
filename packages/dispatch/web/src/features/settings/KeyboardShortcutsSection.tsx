import { Button, Kbd } from "@legion/design/ui";
import {
  Fragment,
  type KeyboardEvent,
  type ReactNode,
  type Ref,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useLocation } from "react-router-dom";

import { SearchBox } from "../../components/SearchBox";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { keyTokens } from "../../hooks/key-text";
import { CHORD_TIMEOUT_MS, comboOf, KeymapPersonContext } from "../../hooks/keymap";
import {
  catalogueEntry,
  type KeymapActionId,
  keepsOwnKeys,
  NO_PERSON_KEYS,
  type PersonKeys,
  SETTINGS_ACTIONS,
} from "../../hooks/keymap-catalogue";
import type { CatalogueEntry } from "../../hooks/keymap-catalogue-entry";
import { changedActionKeys } from "../../hooks/keymap-keys";
import { refusalOf } from "../../hooks/keymap-refusal";
import { SCOPE_LABELS, SCOPE_ORDER, SHORTCUTS_SECTION_ID } from "../../hooks/keymap-scopes";
import { successText, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";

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

function slotsOf(keys: readonly string[]) {
  return keys.map((key, index) => ({ index, key, slot: `key-${index}` }));
}

function spoken(key: string): string {
  return keyTokens(key)
    .map(({ token }) => token)
    .join(" then ");
}

function KeyText({ keys }: { keys: string }): ReactNode {
  return (
    <span className="inline-flex items-center gap-1">
      {keyTokens(keys).map(({ key, token }, step) => (
        <Fragment key={key}>
          {step === 0 ? null : <span className={`text-xs ${textMutedOnCanvas}`}>{" then "}</span>}
          <Kbd>{token}</Kbd>
        </Fragment>
      ))}
    </span>
  );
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
      variant={active === undefined ? "ghost" : "secondary"}
      onBlur={active === undefined ? undefined : onLeave}
      onClick={(event) => {
        if (active === undefined) onStart(event.currentTarget);
      }}
      onKeyDown={active === undefined ? undefined : onKeyDown}
      ref={ref}
      type="button"
    >
      {active === undefined
        ? children
        : active.first === undefined
          ? "Press the new key… Esc cancels"
          : `${spoken(active.first)} then … Esc cancels`}
    </Button>
  );
}

export function KeyboardShortcutsSection({
  readerMoved,
}: {
  readerMoved?: () => boolean;
}): ReactNode {
  const { login, personKeys, update } = useContext(KeymapPersonContext);
  const location = useLocation();
  const [filter, setFilter] = useState("");
  const [recording, setRecording] = useState<Recording>();
  const [refusedReset, setRefusedReset] = useState<RefusedReset>();
  const recordingRef = useRef<Recording | undefined>(undefined);
  const personKeysRef = useRef(personKeys);
  personKeysRef.current = personKeys;
  const timer = useRef<number | undefined>(undefined);
  const addButtons = useRef(new Map<KeymapActionId, HTMLButtonElement>());
  const sectionRef = useRef<HTMLElement>(null);

  const listed = useMemo(
    () =>
      SETTINGS_ACTIONS.map((action): ListedAction => {
        const entry = catalogueEntry(action);
        const keys = personKeys[action] ?? entry.keys;
        const verdict = keys.length === 0 ? undefined : refusalOf(action, keys, personKeys);
        return {
          action,
          changed: personKeys[action] !== undefined,
          entry,
          keys,
          notices: verdict?.kind === "accepted" ? verdict.notices : [],
        };
      }),
    [personKeys]
  );

  useEffect(() => {
    if (location.hash !== `#${SHORTCUTS_SECTION_ID}`) return;
    const frame = window.requestAnimationFrame(() => {
      if (readerMoved?.() === true) return;
      sectionRef.current?.scrollIntoView?.({ block: "start" });
      sectionRef.current?.focus({ preventScroll: true });
    });
    return () => window.cancelAnimationFrame(frame);
  }, [location, readerMoved]);

  useEffect(() => () => window.clearTimeout(timer.current), []);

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
    update(changedActionKeys(personKeysRef.current, current.action, next));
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
    update(changedActionKeys(personKeysRef.current, action, keys));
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
        Change the key of each action, give it a second key, or take its keys away. Your keys are
        kept in this browser, and every open tab uses them at once.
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
            variant="secondary"
            onClick={() => {
              cancel();
              update(NO_PERSON_KEYS);
            }}
          >
            Reset all
          </Button>
        )}
      </div>
      {shown.length === 0 ? (
        <p className={`mt-3 text-sm ${textMutedOnCanvas}`}>No actions match</p>
      ) : null}
      {SCOPE_ORDER.filter((scope) => shown.some(({ entry }) => entry.scope === scope)).map(
        (scope) => (
          <section
            aria-labelledby={`${SHORTCUTS_SECTION_ID}-${scope}`}
            className="mt-4"
            key={scope}
          >
            <h3
              className={`text-xs font-semibold ${textMutedOnCanvas}`}
              id={`${SHORTCUTS_SECTION_ID}-${scope}`}
            >
              {SCOPE_LABELS[scope]}
            </h3>
            <ul className="mt-1">
              {shown
                .filter(({ entry }) => entry.scope === scope)
                .map(({ action, changed, entry, keys, notices }) => {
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
                      <div className="min-w-0 flex-1 basis-56 break-words">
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
                        {slotsOf(keys).map(({ index, key, slot }) => {
                          if (!changeable) return <KeyText key={key} keys={key} />;
                          const changing = ours?.replacing === index ? ours : undefined;
                          return (
                            <span className="inline-flex items-center" key={slot}>
                              <RecorderButton
                                active={changing}
                                label={`Change ${spoken(key)}`}
                                onKeyDown={onRecorderKeyDown}
                                onLeave={leave}
                                onStart={(from) => start(action, index, from)}
                                refusalId={refusalId}
                              >
                                {spoken(key)}
                              </RecorderButton>
                              {changing === undefined ? (
                                <Button
                                  aria-label={`Remove ${spoken(key)}`}
                                  variant="ghost"
                                  onClick={() =>
                                    change(
                                      action,
                                      keys.filter((_, other) => other !== index)
                                    )
                                  }
                                  type="button"
                                >
                                  ×
                                </Button>
                              ) : null}
                            </span>
                          );
                        })}
                        {fixed.map((key) => (
                          <KeyText key={key} keys={key} />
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
                            variant="ghost"
                            onClick={() => reset(action)}
                            type="button"
                          >
                            Reset
                          </Button>
                        ) : null}
                      </div>
                    </li>
                  );
                })}
            </ul>
          </section>
        )
      )}
    </section>
  );
}
