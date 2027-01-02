import { tabButtonId } from "../../components/Tabs";
import type { KeyBinding } from "../../hooks/keymap";
import type { IssueTab } from "../refs/page-routes";

export interface TabChord {
  readonly keys: KeyBinding["keys"];
  readonly label: string;
  readonly tab: IssueTab;
}

const buttonOf = (tab: IssueTab) => document.getElementById(tabButtonId("issue", tab));

export function tabBindings(chords: readonly TabChord[]): KeyBinding[] {
  return chords.map(({ keys, label, tab }) => ({
    effect: "moves the reader",
    id: `tab-${tab}`,
    keys,
    label,
    run: () => buttonOf(tab)?.click(),
    when: () => buttonOf(tab) !== null,
  }));
}
