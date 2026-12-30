import { createContext, useContext, useLayoutEffect, useRef, useSyncExternalStore } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { keyTokens as formattedKeyTokens, IS_MAC } from "./key-text";
import {
  catalogueEntry,
  isKeymapAction,
  type KeymapActionId,
  keysOfAction,
  NO_PERSON_KEYS,
  type PersonKeys,
} from "./keymap-catalogue";

export type KeymapScope =
  | "global"
  | "dialog"
  | "inbox"
  | "project"
  | "architecture"
  | "board"
  | "issue"
  | "document"
  | "agents"
  | "agent-live"
  | "answers"
  | "ask"
  | "tree";

export type ShortcutEffect = "moves the reader" | "moves nothing";

interface BindingRun {
  run: (event: KeyboardEvent) => void;
  effect: ShortcutEffect;
  when?: () => boolean;
  inEditable?: boolean;
  registrationOwner?: object;
  fallback?: boolean;
  help?: boolean;
  palette?: boolean;
  suppressRepeat?: boolean;
}

export interface KeyBinding extends BindingRun {
  id: string;
  action?: never;
  /** The catalogue action the binding runs, which `useKeymap` notes for `actionsOfPress`. */
  catalogueAction?: KeymapActionId;
  keys: string | readonly string[];
  label: string;
}

export interface ActionBinding extends BindingRun {
  action: KeymapActionId;
  id?: string;
  keys?: never;
  label?: string;
}

export type KeymapBinding = KeyBinding | ActionBinding;

export interface KeyBindingDescription {
  enabled: boolean;
  id: string;
  keys: readonly string[];
  label: string;
  scope: KeymapScope;
}

export interface KeyConflict {
  keys: string;
  first: string;
  second: string;
  scope: KeymapScope;
}

export interface KeymapAction {
  id: string;
  keys: readonly string[];
  label: string;
  run: () => void;
  scope: KeymapScope;
}

export const DIALOG_SCOPE: KeymapScope = "dialog";
export const MOD_KEY_LABEL = IS_MAC ? "⌘" : "Ctrl";
export const ALT_KEY_LABEL = IS_MAC ? "⌥" : "Alt";

export function keyTokens(keys: string): string[] {
  return formattedKeyTokens(keys).map(({ token }) => token);
}

export const CHORD_TIMEOUT_MS = 1000;

export interface KeyCombo {
  alt: boolean;
  control: boolean;
  key: string;
  meta: boolean;
  mod: boolean;
  shift: boolean;
}

interface KeyPress {
  altKey: boolean;
  code: string;
  ctrlKey: boolean;
  key: string;
  metaKey: boolean;
  shiftKey: boolean;
}

interface Registration {
  binding: KeyBinding;
  chords: readonly (readonly KeyCombo[])[];
  scope: KeymapScope;
  texts: readonly { prefixes: readonly string[]; whole: string }[];
}

const MODIFIER_KEYS: Record<string, true> = {
  Alt: true,
  AltGraph: true,
  Control: true,
  Meta: true,
  Shift: true,
};

function parseCombo(text: string): KeyCombo {
  const parts = text.split("+");
  const key = parts.pop();
  if (key === undefined || key === "") {
    throw new Error(`Keymap: "${text}" has no key`);
  }
  const combo: KeyCombo = {
    alt: false,
    control: false,
    key,
    meta: false,
    mod: false,
    shift: false,
  };
  for (const part of parts) {
    switch (part) {
      case "$mod":
        combo.mod = true;
        break;
      case "Control":
      case "Ctrl":
        combo.control = true;
        break;
      case "Meta":
        combo.meta = true;
        break;
      case "Alt":
        combo.alt = true;
        break;
      case "Shift":
        combo.shift = true;
        break;
      default:
        throw new Error(`Keymap: unknown modifier "${part}" in "${text}"`);
    }
  }
  return combo;
}

export function parseChord(keys: string): KeyCombo[] {
  return keys.trim().split(/\s+/).map(parseCombo);
}

export function comboOf(press: KeyboardEvent, isMac = IS_MAC): string | null {
  if (MODIFIER_KEYS[press.key] === true) return null;
  const physical =
    press.altKey && isMac
      ? (/^Key([A-Z])$/.exec(press.code)?.[1]?.toLowerCase() ??
        /^Digit([0-9])$/.exec(press.code)?.[1])
      : undefined;
  let key = physical ?? (press.key === " " ? "Space" : press.key);
  if (key === "" || /\s/.test(key) || key === "Unidentified" || key === "Dead") return null;
  const letter = key.length === 1 && key.toLowerCase() !== key.toUpperCase();
  if (letter) key = press.shiftKey ? key.toUpperCase() : key.toLowerCase();
  const modifiers = [
    (isMac ? press.metaKey : press.ctrlKey) ? "$mod" : undefined,
    isMac && press.ctrlKey ? "Control" : undefined,
    !isMac && press.metaKey ? "Meta" : undefined,
    press.altKey ? "Alt" : undefined,
    press.shiftKey && (letter || key.length > 1) ? "Shift" : undefined,
  ];
  return [...modifiers.filter((modifier) => modifier !== undefined), key].join("+");
}

export function ariaKeyshortcuts(keys: readonly string[], isMac = IS_MAC): string {
  return keys
    .map((key) => key.trim())
    .filter((key) => key !== "" && !/\s/.test(key))
    .map((key) => {
      const parts = key.split("+");
      const last = parts.pop() ?? "";
      const named = last.length === 1 ? last.toUpperCase() : last;
      const modifiers = parts.map((part) =>
        part === "Ctrl" ? "Control" : part === "$mod" ? (isMac ? "Meta" : "Control") : part
      );
      return [...modifiers, named].join("+");
    })
    .join(" ");
}

function keysOf(binding: KeyBinding): readonly string[] {
  return typeof binding.keys === "string" ? [binding.keys] : binding.keys;
}

function physicalCode(key: string): string | undefined {
  if (/^[a-z]$/i.test(key)) {
    return `Key${key.toUpperCase()}`;
  }
  return /^[0-9]$/.test(key) ? `Digit${key}` : undefined;
}

function matchesCombo(combo: KeyCombo, press: KeyPress, isMac: boolean): boolean {
  const sameCharacter =
    press.key.length === 1
      ? press.key.toLowerCase() === combo.key.toLowerCase()
      : press.key === combo.key;
  const samePosition = combo.alt && isMac && press.code === physicalCode(combo.key);
  if (!(sameCharacter || samePosition) || combo.alt !== press.altKey) {
    return false;
  }
  const shiftEncodedInKey =
    combo.key.length === 1 && combo.key.toLowerCase() === combo.key.toUpperCase();
  if (!shiftEncodedInKey && combo.shift !== press.shiftKey) {
    return false;
  }
  return press.ctrlKey === holdsControl(combo, isMac) && press.metaKey === holdsMeta(combo, isMac);
}

function holdsControl(combo: KeyCombo, isMac: boolean): boolean {
  return combo.control || (combo.mod && !isMac);
}

function holdsMeta(combo: KeyCombo, isMac: boolean): boolean {
  return combo.meta || (combo.mod && isMac);
}

function pressText(combo: KeyCombo, isMac: boolean): string {
  const held = [combo.alt, combo.shift, holdsControl(combo, isMac), holdsMeta(combo, isMac)];
  return `${held.map(Number).join("")}${combo.key.toLowerCase()}`;
}

export function sameCombo(a: KeyCombo, b: KeyCombo, isMac: boolean): boolean {
  return pressText(a, isMac) === pressText(b, isMac);
}

export function isStrictPrefix(
  shorter: readonly KeyCombo[],
  longer: readonly KeyCombo[],
  isMac: boolean
): boolean {
  return (
    shorter.length < longer.length &&
    shorter.every((combo, index) => sameCombo(combo, longer[index] as KeyCombo, isMac))
  );
}

function chordText(
  chord: readonly KeyCombo[],
  isMac: boolean
): { prefixes: string[]; whole: string } {
  const presses = chord.map((combo) => pressText(combo, isMac));
  const prefixes: string[] = [];
  for (let length = 1; length < presses.length; length += 1) {
    prefixes.push(presses.slice(0, length).join(" "));
  }
  return { prefixes, whole: presses.join(" ") };
}

export const PANEL_ATTRIBUTE = "data-anchored-panel";
const IN_PANEL = `[${PANEL_ATTRIBUTE}]`;
export const WAITING_PANEL_ATTRIBUTE = "data-waiting-panel";
const WAITING_PANEL = `[${WAITING_PANEL_ATTRIBUTE}]`;
const LIST_TRIGGER = '[aria-haspopup="listbox"]';

const COMMIT_ON_BLUR_TYPES: Record<string, true> = {
  email: true,
  number: true,
  password: true,
  search: true,
  tel: true,
  text: true,
  url: true,
};

const TEXT_INPUT_TYPES: Record<string, true> = {
  ...COMMIT_ON_BLUR_TYPES,
  date: true,
  "datetime-local": true,
  month: true,
  time: true,
  week: true,
};

export function takesText(element: Element): boolean {
  if (element instanceof HTMLElement && element.isContentEditable) {
    return true;
  }
  if (element instanceof HTMLInputElement) {
    return TEXT_INPUT_TYPES[element.type] === true;
  }
  return element.tagName === "TEXTAREA";
}

export function commitsOnBlur(element: Element): boolean {
  if (element instanceof HTMLInputElement) {
    return COMMIT_ON_BLUR_TYPES[element.type] === true;
  }
  return takesText(element);
}

export function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) {
    return false;
  }
  const panel = target.closest(IN_PANEL);
  if (
    takesText(target) ||
    (panel !== null && panel.getAttribute("aria-modal") !== "true") ||
    document.querySelector(WAITING_PANEL) !== null
  ) {
    return true;
  }
  if (target instanceof HTMLInputElement) {
    return false;
  }
  return target.tagName === "SELECT" || target.matches(LIST_TRIGGER);
}

export interface KeymapOptions {
  isMac?: boolean;
  clearTimeout?: (handle: number) => void;
  setTimeout?: (callback: () => void, ms: number) => number;
  strict?: boolean;
}

export interface Keymap {
  actions(): KeymapAction[];
  /** The catalogue actions whose keys this press completes, after any first presses waiting, in
   *  the scopes it reaches: the bindings `handleKeyDown` would choose among, before their `when`s.
   *  A repeat of a held key whose press the registry read completes none. It changes nothing. */
  actionsOfPress(event: KeyboardEvent): KeymapActionId[];
  describe(): KeyBindingDescription[];
  conflicts(): KeyConflict[];
  effectOf(event: KeyboardEvent): ShortcutEffect | undefined;
  handleKeyDown(event: KeyboardEvent): void;
  pending(): string;
  pushScope(scope: KeymapScope): () => void;
  register(scope: KeymapScope, bindings: readonly KeyBinding[]): () => void;
  revision(): number;
  subscribe(listener: () => void): () => void;
  suppressRepeatsFor(event: KeyboardEvent): void;
}

interface Resolution {
  exact: Registration | undefined;
  partial: boolean;
  /** The presses complete some binding's key, whether or not that binding applies now. */
  complete: boolean;
}

export function createKeymap(options: KeymapOptions = {}): Keymap {
  const isMac = options.isMac ?? IS_MAC;
  const schedule = options.setTimeout ?? ((callback, ms) => window.setTimeout(callback, ms));
  const unschedule = options.clearTimeout ?? ((handle) => window.clearTimeout(handle));
  const strict = options.strict ?? false;

  const registrations: Registration[] = [];
  const byChord = new Map<string, Set<Registration>>();
  const byPrefix = new Map<string, Set<Registration>>();
  const scopes: KeymapScope[] = [];
  const listeners = new Set<() => void>();
  let pending: KeyPress[] = [];
  let pendingTimer: number | undefined;
  let pendingKeys = "";
  let registrationRevision = 0;
  /** The keys, by `code` or else `key`, whose last fresh press the registry read, so that their
   *  repeats run nothing: "taken" where it kept that press from the page, and keeps the repeats
   *  too, and "left" where the press completed a key whose binding did not apply, and the page
   *  has the repeats as it had the press. */
  const consumedKeys = new Map<string, "left" | "taken">();
  /** How the registry read the press of the key `event` repeats, if `event` is a repeat of one. */
  const heldOver = (event: KeyboardEvent) =>
    event.repeat ? consumedKeys.get(event.code || event.key) : undefined;

  const notify = () => {
    pendingKeys = pending.map((press) => press.key).join(" ");
    for (const listener of listeners) {
      listener();
    }
  };

  const clearPending = () => {
    if (pendingTimer !== undefined) {
      unschedule(pendingTimer);
      pendingTimer = undefined;
    }
    if (pending.length > 0) {
      pending = [];
      notify();
    }
  };

  const reportConflict = (message: string) => {
    if (strict) {
      throw new Error(message);
    }
    console.error(message);
  };

  const entriesOf = (registration: Registration) =>
    registration.texts.flatMap(({ prefixes, whole }) => [
      { map: byChord, text: whole },
      ...prefixes.map((text) => ({ map: byPrefix, text })),
    ]);

  const checkPrefixConflicts = (incoming: readonly Registration[]) => {
    const reportPrefixes = (candidate: Registration, other: Registration) => {
      if (
        candidate.scope !== other.scope &&
        (candidate.binding.fallback === true || other.binding.fallback === true)
      ) {
        return;
      }
      // In one scope a fallback whose key is the first press of another binding's key yields to
      // it (`resolve`), so only a key that is the first press of a fallback's is a conflict there.
      for (const chord of candidate.chords) {
        for (const otherChord of other.chords) {
          if (
            (isStrictPrefix(chord, otherChord, isMac) && candidate.binding.fallback !== true) ||
            (isStrictPrefix(otherChord, chord, isMac) && other.binding.fallback !== true)
          ) {
            reportConflict(
              `Keymap: "${candidate.binding.id}" (${candidate.scope}) and "${other.binding.id}" (${other.scope}) conflict — one key sequence is a prefix of the other`
            );
          }
        }
      }
    };
    for (const candidate of incoming) {
      const near = new Set<Registration>();
      for (const { prefixes, whole } of candidate.texts) {
        for (const prefix of prefixes) {
          for (const other of byChord.get(prefix) ?? []) near.add(other);
        }
        for (const other of byPrefix.get(whole) ?? []) near.add(other);
      }
      if (near.size > 0) {
        for (const other of registrations) {
          if (near.has(other)) reportPrefixes(candidate, other);
        }
      }
      for (const other of incoming) {
        if (other !== candidate) reportPrefixes(candidate, other);
      }
    }
  };

  const resolve = (presses: readonly KeyPress[], editable: boolean): Resolution => {
    const stack: KeymapScope[] = scopes.includes(DIALOG_SCOPE)
      ? [DIALOG_SCOPE]
      : ["global", ...scopes];
    let complete = false;
    for (let depth = stack.length - 1; depth >= 0; depth -= 1) {
      const scope = stack[depth];
      let exact: Registration | undefined;
      let fallback: Registration | undefined;
      let partial = false;
      for (const registration of registrations) {
        const { binding } = registration;
        if (registration.scope !== scope || (editable && binding.inEditable !== true)) {
          continue;
        }
        for (const chord of registration.chords) {
          if (
            chord.length < presses.length ||
            !presses.every((press, index) => matchesCombo(chord[index] as KeyCombo, press, isMac))
          ) {
            continue;
          }
          if (chord.length > presses.length) {
            // In a text field a first press is the person's letter unless its binding applies now.
            if (!editable || binding.when?.() !== false) partial = true;
          } else {
            complete = true;
            if (binding.fallback === true) {
              if (fallback === undefined && binding.when?.() !== false) fallback = registration;
            } else if (exact === undefined && binding.when?.() !== false) {
              exact = registration;
            }
          }
        }
      }
      // A first press of a binding's key waits for the rest before the scope's fallback takes it.
      const chosen = exact ?? (partial ? undefined : fallback);
      if (chosen !== undefined || partial) {
        return { complete, exact: chosen, partial };
      }
    }
    return { complete, exact: undefined, partial: false };
  };

  const unread = (event: KeyboardEvent): boolean =>
    event.defaultPrevented ||
    inputMethodKey(event) ||
    MODIFIER_KEYS[event.key] === true ||
    (event.repeat && pending.length > 0);

  const pressOf = (event: KeyboardEvent): KeyPress => ({
    altKey: event.altKey,
    code: event.code,
    ctrlKey: event.ctrlKey,
    key: event.key === " " ? "Space" : event.key,
    metaKey: event.metaKey,
    shiftKey: event.shiftKey,
  });

  const readThePress = (
    event: KeyboardEvent
  ): { presses: KeyPress[]; resolution: Resolution } | undefined => {
    if (unread(event)) return undefined;
    const editable = isEditableTarget(event.target);
    const press = pressOf(event);
    const presses = [...pending, press];
    const resolution = resolve(presses, editable);
    if (
      resolution.exact === undefined &&
      !resolution.partial &&
      !resolution.complete &&
      pending.length > 0
    ) {
      return { presses: [press], resolution: resolve([press], editable) };
    }
    return { presses, resolution };
  };

  const matchesOf = (presses: readonly KeyPress[], editable: boolean) => {
    const stack: KeymapScope[] = scopes.includes(DIALOG_SCOPE)
      ? [DIALOG_SCOPE]
      : ["global", ...scopes];
    const exact: KeymapActionId[] = [];
    let partial = false;
    let complete = false;
    for (const { binding, chords, scope } of registrations) {
      if (!stack.includes(scope) || (editable && binding.inEditable !== true)) continue;
      for (const chord of chords) {
        if (
          chord.length < presses.length ||
          !presses.every((press, index) => matchesCombo(chord[index] as KeyCombo, press, isMac))
        ) {
          continue;
        }
        if (chord.length > presses.length) {
          if (!editable || binding.when?.() !== false) partial = true;
        } else {
          complete = true;
          if (binding.catalogueAction !== undefined) exact.push(binding.catalogueAction);
        }
      }
    }
    return { complete, exact, partial };
  };

  return {
    actions() {
      const stack: KeymapScope[] = ["global", ...scopes];
      const dialog = stack.lastIndexOf(DIALOG_SCOPE);
      const beneath = dialog === -1 ? stack : stack.slice(0, dialog);
      const offered: KeymapAction[] = [];
      const seen = new Set<KeymapScope>();
      for (let depth = beneath.length - 1; depth >= 0; depth -= 1) {
        const scope = beneath[depth] as KeymapScope;
        if (seen.has(scope)) {
          continue;
        }
        seen.add(scope);
        const inScope: KeymapAction[] = [];
        for (const registration of registrations) {
          const { binding } = registration;
          const keys = keysOf(binding);
          if (
            registration.scope !== scope ||
            !(binding.palette ?? (keys.length <= 1 && binding.inEditable !== true)) ||
            binding.when?.() === false
          ) {
            continue;
          }
          const live = () => {
            if (registrations.includes(registration)) return registration;
            if (binding.registrationOwner === undefined) return undefined;
            return registrations.find(
              (candidate) =>
                candidate.scope === scope &&
                candidate.binding.id === binding.id &&
                candidate.binding.registrationOwner === binding.registrationOwner
            );
          };
          inScope.push({
            id: binding.id,
            get keys() {
              const current = live();
              return current === undefined ? [] : keysOf(current.binding);
            },
            label: binding.label,
            run: () => {
              const current = live()?.binding;
              if (current !== undefined && current.when?.() !== false) {
                current.run(new KeyboardEvent("keydown", { key: keysOf(current)[0] ?? "" }));
              }
            },
            scope,
          });
        }
        inScope.sort((a, b) => a.label.localeCompare(b.label, "en"));
        offered.push(...inScope);
      }
      return offered;
    },
    actionsOfPress(event) {
      if (unread(event) || heldOver(event) !== undefined) return [];
      const editable = isEditableTarget(event.target);
      const press = pressOf(event);
      const read = matchesOf([...pending, press], editable);
      if (!read.complete && !read.partial && pending.length > 0) {
        return matchesOf([press], editable).exact;
      }
      return read.exact;
    },
    conflicts() {
      const editable = isEditableTarget(document.activeElement);
      const enabled = registrations.filter(
        ({ binding }) =>
          binding.fallback !== true &&
          (!editable || binding.inEditable === true) &&
          binding.when?.() !== false
      );
      const found: KeyConflict[] = [];
      enabled.forEach((first, index) => {
        for (const second of enabled.slice(index + 1)) {
          if (second.scope !== first.scope) continue;
          first.chords.forEach((chord, at) => {
            const clash = second.chords.some(
              (other) =>
                other.length === chord.length &&
                other.every((combo, step) => sameCombo(combo, chord[step] as KeyCombo, isMac))
            );
            if (clash) {
              found.push({
                first: first.binding.id,
                keys: keysOf(first.binding)[at] ?? "",
                scope: first.scope,
                second: second.binding.id,
              });
            }
          });
        }
      });
      return found;
    },
    describe() {
      const described = new Map<string, KeyBindingDescription>();
      for (const { binding, scope } of registrations) {
        if (binding.help === false) continue;
        const enabled = binding.when?.() !== false;
        const key = `${scope}\u0000${binding.id}`;
        const seen = described.get(key);
        if (seen === undefined) {
          described.set(key, {
            enabled,
            id: binding.id,
            keys: keysOf(binding),
            label: binding.label,
            scope,
          });
        } else {
          seen.enabled ||= enabled;
        }
      }
      return [...described.values()];
    },
    effectOf(event) {
      if (unread(event)) return undefined;
      // A repeat of a held key whose press the registry read runs nothing: the page has it only
      // where the page had the press.
      const held = heldOver(event);
      if (held !== undefined) return held === "taken" ? "moves nothing" : undefined;
      const resolution = readThePress(event)?.resolution;
      if (resolution?.exact !== undefined) {
        return resolution.exact.binding.effect;
      }
      return resolution?.partial === true ? "moves nothing" : undefined;
    },
    handleKeyDown(event) {
      const key = event.code || event.key;
      if (!event.repeat) consumedKeys.delete(key);
      const held = heldOver(event);
      if (held !== undefined) {
        if (held === "taken" && !event.defaultPrevented && !inputMethodKey(event)) {
          event.preventDefault();
        }
        return;
      }
      const read = readThePress(event);
      if (read === undefined) {
        return;
      }
      const { presses, resolution } = read;
      if (resolution.exact !== undefined) {
        event.preventDefault();
        clearPending();
        if (resolution.exact.binding.suppressRepeat || presses.length > 1) {
          consumedKeys.set(key, "taken");
        }
        resolution.exact.binding.run(event);
        return;
      }
      if (resolution.partial && !event.repeat) {
        event.preventDefault();
        consumedKeys.set(key, "taken");
        if (pendingTimer !== undefined) {
          unschedule(pendingTimer);
        }
        pending = presses;
        pendingTimer = schedule(() => {
          pendingTimer = undefined;
          clearPending();
        }, CHORD_TIMEOUT_MS);
        notify();
        return;
      }
      // The presses complete a key whose binding does not apply: holding the last one runs nothing.
      if (resolution.complete && presses.length > 1) consumedKeys.set(key, "left");
      clearPending();
    },
    suppressRepeatsFor(event) {
      consumedKeys.set(event.code || event.key, "taken");
      clearPending();
    },
    pending() {
      return pendingKeys;
    },
    pushScope(scope) {
      scopes.push(scope);
      return () => {
        const index = scopes.lastIndexOf(scope);
        if (index !== -1) {
          scopes.splice(index, 1);
        }
      };
    },
    register(scope, bindings) {
      const incoming = bindings.map((binding) => {
        const chords = keysOf(binding).map((keys) => keys.trim().split(/\s+/).map(parseCombo));
        return { binding, chords, scope, texts: chords.map((chord) => chordText(chord, isMac)) };
      });
      checkPrefixConflicts(incoming);
      registrations.push(...incoming);
      for (const registration of incoming) {
        for (const { map, text } of entriesOf(registration)) {
          const filed = map.get(text) ?? new Set<Registration>();
          filed.add(registration);
          map.set(text, filed);
        }
      }
      registrationRevision += 1;
      notify();
      return () => {
        for (const registration of incoming) {
          const index = registrations.indexOf(registration);
          if (index !== -1) {
            registrations.splice(index, 1);
            for (const { map, text } of entriesOf(registration)) {
              const filed = map.get(text);
              filed?.delete(registration);
              if (filed?.size === 0) map.delete(text);
            }
          }
        }
        registrationRevision += 1;
        notify();
      };
    },
    revision() {
      return registrationRevision;
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

export const appKeymap = createKeymap({ strict: import.meta.env?.DEV === true });

export const KeymapPersonContext = createContext<{
  login: string | undefined;
  personKeys: PersonKeys;
  update: (keys: PersonKeys) => void;
}>({ login: undefined, personKeys: NO_PERSON_KEYS, update: () => undefined });

export function useActionKeys(action: KeymapActionId): readonly string[] {
  return keysOfAction(action, useContext(KeymapPersonContext).personKeys);
}

export function useKeymap(scope: KeymapScope, bindings: readonly KeymapBinding[]): void {
  const { personKeys } = useContext(KeymapPersonContext);
  const resolved = bindings.map((binding): KeyBinding => {
    if (binding.action === undefined) return binding;
    const { action } = binding;
    if (!isKeymapAction(action)) {
      throw new Error(`Keymap: "${action}" is no action of the catalogue`);
    }
    const entry = catalogueEntry(action);
    return {
      ...binding,
      action: undefined,
      get effect() {
        return binding.effect;
      },
      catalogueAction: action,
      id: binding.id ?? entry.id,
      inEditable: entry.inEditable === true || binding.inEditable === true,
      keys: keysOfAction(action, personKeys),
      label: binding.label ?? entry.label,
      palette: binding.palette ?? entry.palette,
      suppressRepeat: entry.repeats !== true,
    };
  });
  const latest = useRef(resolved);
  latest.current = resolved;
  const signature = resolved.map((binding) => `${binding.id}=${keysOf(binding).join(",")}`).join();

  // biome-ignore lint/correctness/useExhaustiveDependencies: `signature` stands in for `bindings`, whose closures, effect and label are read through `latest`
  useLayoutEffect(() => {
    const proxies = latest.current.map((binding, index) => ({
      ...binding,
      registrationOwner: latest,
      get effect() {
        return latest.current[index]?.effect ?? binding.effect;
      },
      get label() {
        return latest.current[index]?.label ?? binding.label;
      },
      run: (event: KeyboardEvent) => latest.current[index]?.run(event),
      when: () => latest.current[index]?.when?.() !== false,
    }));
    return appKeymap.register(scope, proxies);
  }, [scope, signature]);
}

export function useKeymapScope(scope: KeymapScope | null): void {
  useLayoutEffect(() => (scope === null ? undefined : appKeymap.pushScope(scope)), [scope]);
}

export function usePendingChord(): string {
  return useSyncExternalStore(appKeymap.subscribe, appKeymap.pending);
}

export function useKeymapRevision(): number {
  return useSyncExternalStore(appKeymap.subscribe, appKeymap.revision);
}
