import { createDraftStore } from "../writes/draft-store";
import { type Shape, shape } from "../writes/tab-storage";

const store = createDraftStore("going");

const PANEL_BOX = "panel-box";

const panelBoxShape = shape.record({ run: shape.optional(shape.string), text: shape.string });

export function entriesOf<T>(inner: Shape<T>): Shape<Readonly<Record<string, T>>> {
  return (value): value is Readonly<Record<string, T>> =>
    typeof value === "object" &&
    value !== null &&
    !Array.isArray(value) &&
    Object.values(value).every(inner);
}

export function keepGoingDraft(login: string | undefined, key: string, kept: object | undefined) {
  if (login === undefined) return;
  store.signedIn(login);
  store.set(key, kept === undefined ? "" : JSON.stringify(kept));
}

export function keptGoingDraft(login: string | undefined, key: string): unknown {
  if (login === undefined) return undefined;
  store.signedIn(login);
  const text = store.read(key);
  if (text === "") return undefined;
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

export function forgetGoingDraft(key: string): void {
  store.set(key, "");
}

export function keepPanelBox(login: string | undefined, run: string | undefined, text: string) {
  keepGoingDraft(login, PANEL_BOX, text.trim() === "" ? undefined : { run, text });
}

export function keptPanelBox(login: string | undefined, run: string | undefined): string {
  const kept = keptGoingDraft(login, PANEL_BOX);
  return panelBoxShape(kept) && kept.run === run ? kept.text : "";
}

export const goingDraftsSignedIn = store.signedIn;

export const goingDraftsSignedOut = store.signedOut;

export const resetGoingDrafts = store.reset;
