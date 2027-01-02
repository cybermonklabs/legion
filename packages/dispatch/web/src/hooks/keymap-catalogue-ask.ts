import { OPTION_KEYS } from "./keymap-catalogue-list";
import type { ScopeTable } from "./keymap-entry";

const pick = (place: number) =>
  ({ label: `Pick option ${place}`, keys: [], palette: true, surface: "ask" }) as const;

export const ASK_ACTIONS = {
  option: {
    label: "Pick an option",
    keys: [],
    fixedKeys: OPTION_KEYS,
    palette: false,
    surface: "ask",
  },
  answer: {
    label: "Put the cursor in the answer box",
    keys: [],
    fixedKeys: ["Enter"],
    palette: true,
    surface: "ask",
  },
  "option-1": pick(1),
  "option-2": pick(2),
  "option-3": pick(3),
  "option-4": pick(4),
  "option-5": pick(5),
  "option-6": pick(6),
  "option-7": pick(7),
  "option-8": pick(8),
  "option-9": pick(9),
  rewrite: {
    label: "Rewrite",
    keys: ["r"],
    palette: true,
    surface: "ask",
  },
  "rewrite-with-instructions": {
    label: "Rewrite with instructions…",
    keys: ["Shift+R"],
    palette: true,
    surface: "ask",
  },
  "ask-back": {
    label: "Ask back",
    keys: ["b"],
    palette: true,
    surface: "ask",
  },
  "hand-on": {
    label: "Hand this question to…",
    keys: ["Shift+A"],
    palette: true,
    surface: "ask",
  },
  decline: {
    label: "Decline to answer",
    keys: ["n"],
    palette: true,
    surface: "ask",
  },
  define: {
    label: "Define selected words",
    keys: ["d"],
    palette: true,
    surface: "ask",
  },
  original: {
    label: "Show or hide the original wording",
    keys: ["w"],
    palette: true,
    surface: "ask",
  },
  send: {
    label: "Send the answer, or the question back",
    keys: [],
    fixedKeys: ["$mod+Enter"],
    inEditable: true,
    palette: false,
    surface: "ask",
  },
  "close-definition": {
    label: "Close a definition",
    keys: [],
    fixedKeys: ["Escape"],
    inEditable: true,
    palette: false,
    surface: "ask",
  },
} as const satisfies ScopeTable;
