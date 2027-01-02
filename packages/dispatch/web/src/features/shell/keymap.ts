import {
  type RefObject,
  useInsertionEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { PANEL_ATTRIBUTE, WAITING_PANEL_ATTRIBUTE } from "../../components/panel-attribute";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { MODIFIER_KEYS } from "../../lib/modifier-keys";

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
  | "threads"
  | "tree";

export type ShortcutEffect = "moves the reader" | "moves nothing";

export interface KeyBinding {
  id: string;
  keys: string | readonly string[];
  label: string;
  run: (event: KeyboardEvent) => void;
  effect: ShortcutEffect;
  when?: () => boolean;
  inEditable?: boolean;
  fallback?: boolean;
  help?: boolean;
  palette?: boolean;
  suppressRepeat?: boolean;
}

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
const IS_MAC = navigator.userAgent.includes("Mac");
export const MOD_KEY_LABEL = IS_MAC ? "⌘" : "Ctrl";
export const ALT_KEY_LABEL = IS_MAC ? "⌥" : "Alt";

const KEY_GLYPHS: Record<string, string> = {
  Alt: ALT_KEY_LABEL,
  ArrowDown: "↓",
  ArrowLeft: "←",
  ArrowRight: "→",
  ArrowUp: "↑",
  Escape: "Esc",
};

export function keyTokens(keys: string): string[] {
  return keys
    .trim()
    .split(/\s+/)
    .map((combo) =>
      combo
        .split("+")
        .map((part) => (part === "$mod" ? MOD_KEY_LABEL : (KEY_GLYPHS[part] ?? part)))
        .join("+")
    );
}

const CHORD_TIMEOUT_MS = 1000;

interface KeyCombo {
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
  pressedAt: number;
  shiftKey: boolean;
}

interface Registration {
  binding: KeyBinding;
  chords: readonly (readonly KeyCombo[])[];
  scope: KeymapScope;
  texts: readonly { prefixes: readonly string[]; whole: string }[];
}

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

function sameCombo(a: KeyCombo, b: KeyCombo, isMac: boolean): boolean {
  return pressText(a, isMac) === pressText(b, isMac);
}

function isStrictPrefix(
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

const IN_PANEL = `[${PANEL_ATTRIBUTE}]`;
const WAITING_PANEL = `[${WAITING_PANEL_ATTRIBUTE}]`;
export const LIST_TRIGGER = '[aria-haspopup="listbox"]';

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

const PAGE_KEY_TAKERS = "input, [role='checkbox']";

export function takesPageKeys(element: Element | null): boolean {
  return element?.matches(PAGE_KEY_TAKERS) === true;
}

export interface KeymapOptions {
  isMac?: boolean;
  clearTimeout?: (handle: number) => void;
  setTimeout?: (callback: () => void, ms: number) => number;
  strict?: boolean;
}

export interface Keymap {
  actions(): KeymapAction[];
  describe(): KeyBindingDescription[];
  dropPending(): void;
  conflicts(): KeyConflict[];
  effectOf(event: KeyboardEvent): ShortcutEffect | undefined;
  handleKeyDown(event: KeyboardEvent): void;
  pending(): string;
  pushScope(scope: KeymapScope): () => void;
  register(scope: KeymapScope, bindings: readonly KeyBinding[]): () => void;
  subscribe(listener: () => void): () => void;
}

interface Resolution {
  exact: Registration | undefined;
  partial: boolean;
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
  let consumedKey: string | undefined;

  const showSign = (presses: readonly KeyPress[]) => {
    pendingKeys = presses.map((press) => press.key).join(" ");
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
      showSign(pending);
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
      for (const chord of candidate.chords) {
        for (const otherChord of other.chords) {
          if (
            isStrictPrefix(chord, otherChord, isMac) ||
            isStrictPrefix(otherChord, chord, isMac)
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
    let held: Registration | undefined;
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
            partial = true;
          } else if (binding.fallback === true) {
            if (fallback === undefined && binding.when?.() !== false) fallback = registration;
          } else if (exact === undefined && binding.when?.() !== false) {
            exact = registration;
          }
        }
      }
      if (held === undefined && (exact !== undefined || partial)) {
        return { exact: exact ?? fallback, partial };
      }
      if (held !== undefined && partial) {
        return { exact, partial };
      }
      held ??= fallback;
    }
    return { exact: held, partial: false };
  };

  const readThePress = (
    event: KeyboardEvent
  ): { presses: KeyPress[]; resolution: Resolution } | undefined => {
    if (event.defaultPrevented || inputMethodKey(event) || MODIFIER_KEYS[event.key] === true) {
      return undefined;
    }
    const editable = isEditableTarget(event.target);
    const press: KeyPress = {
      altKey: event.altKey,
      code: event.code,
      ctrlKey: event.ctrlKey,
      key: event.key === " " ? "Space" : event.key,
      metaKey: event.metaKey,
      pressedAt: event.timeStamp,
      shiftKey: event.shiftKey,
    };
    const last = pending.at(-1);
    const tooLate =
      pendingTimer === undefined &&
      last !== undefined &&
      event.timeStamp - last.pressedAt >= CHORD_TIMEOUT_MS;
    const before = tooLate ? [] : pending;
    const presses = [...before, press];
    const resolution = resolve(presses, editable);
    if (resolution.exact === undefined && !resolution.partial && before.length > 0) {
      return { presses: [press], resolution: resolve([press], editable) };
    }
    return { presses, resolution };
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
          inScope.push({
            id: binding.id,
            keys,
            label: binding.label,
            run: () => {
              if (registrations.includes(registration) && binding.when?.() !== false) {
                binding.run(new KeyboardEvent("keydown", { key: keys[0] ?? "" }));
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
    dropPending: clearPending,
    effectOf(event) {
      const resolution = readThePress(event)?.resolution;
      if (resolution?.exact !== undefined) {
        return resolution.exact.binding.effect;
      }
      return resolution?.partial === true ? "moves nothing" : undefined;
    },
    handleKeyDown(event) {
      const key = event.code || event.key;
      if (!event.repeat) consumedKey = undefined;
      else if (consumedKey === key && !inputMethodKey(event)) {
        event.preventDefault();
        return;
      }
      const read = readThePress(event);
      if (read === undefined) {
        if (event.defaultPrevented && pendingTimer === undefined) clearPending();
        return;
      }
      const { presses, resolution } = read;
      if (resolution.exact !== undefined) {
        event.preventDefault();
        clearPending();
        if (resolution.exact.binding.suppressRepeat) consumedKey = key;
        resolution.exact.binding.run(event);
        return;
      }
      if (resolution.partial) {
        event.preventDefault();
        if (pendingTimer !== undefined) {
          unschedule(pendingTimer);
        }
        pending = presses;
        pendingTimer = schedule(() => {
          pendingTimer = undefined;
          showSign([]);
        }, CHORD_TIMEOUT_MS);
        showSign(pending);
        return;
      }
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
      };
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

function signatureOf(bindings: readonly KeyBinding[]): string {
  return bindings.map((binding) => `${binding.id}=${keysOf(binding).join(",")}`).join();
}

function proxiesOf(
  latest: RefObject<readonly KeyBinding[]>,
  bindings: readonly KeyBinding[]
): KeyBinding[] {
  return bindings.map((binding, index) => ({
    ...binding,
    get effect() {
      return latest.current[index]?.effect ?? binding.effect;
    },
    get label() {
      return latest.current[index]?.label ?? binding.label;
    },
    run: (event: KeyboardEvent) => latest.current[index]?.run(event),
    when: () => latest.current[index]?.when?.() !== false,
  }));
}

/** Registers `bindings` in `scope` while the caller is mounted. Bindings drawn in render are
 *  given as the array. Bindings whose `run` or `when` read a ref are given as `build`, which is
 *  called only in the layout effect of each commit, so no ref is read in render: the registry
 *  holds what it built from the commit on, before any later event reads it. */
export function useKeymap(
  scope: KeymapScope,
  bindings: readonly KeyBinding[] | (() => readonly KeyBinding[])
): void {
  useDrawnKeymap(scope, typeof bindings === "function" ? null : bindings);
  useBuiltKeymap(scope, typeof bindings === "function" ? bindings : null);
}

function useDrawnKeymap(scope: KeymapScope, bindings: readonly KeyBinding[] | null): void {
  const latest = useRef<readonly KeyBinding[]>(bindings ?? []);
  useInsertionEffect(() => {
    if (bindings !== null) latest.current = bindings;
  });
  const signature = bindings === null ? null : signatureOf(bindings);
  const [registered, setRegistered] = useState({ bindings, scope, signature });
  if (registered.scope !== scope || registered.signature !== signature) {
    setRegistered({ bindings, scope, signature });
  }

  useLayoutEffect(() => {
    if (registered.bindings === null) return;
    return appKeymap.register(registered.scope, proxiesOf(latest, registered.bindings));
  }, [registered]);
}

function useBuiltKeymap(scope: KeymapScope, build: (() => readonly KeyBinding[]) | null): void {
  const latest = useRef<readonly KeyBinding[]>([]);
  const registered = useRef<{
    readonly scope: KeymapScope;
    readonly signature: string;
    readonly unregister: () => void;
  } | null>(null);
  useLayoutEffect(() => {
    if (build === null) return;
    const bindings = build();
    latest.current = bindings;
    const signature = signatureOf(bindings);
    const held = registered.current;
    if (held !== null && held.scope === scope && held.signature === signature) return;
    held?.unregister();
    registered.current = {
      scope,
      signature,
      unregister: appKeymap.register(scope, proxiesOf(latest, bindings)),
    };
  });
  useLayoutEffect(
    () => () => {
      registered.current?.unregister();
      registered.current = null;
    },
    []
  );
}

export function useKeymapScope(scope: KeymapScope | null): void {
  useLayoutEffect(() => (scope === null ? undefined : appKeymap.pushScope(scope)), [scope]);
}

export function usePendingChord(): string {
  return useSyncExternalStore(appKeymap.subscribe, appKeymap.pending);
}
