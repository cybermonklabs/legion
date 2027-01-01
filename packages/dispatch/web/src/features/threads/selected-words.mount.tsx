import type { ShellMountContribution } from "../../contributions/mount";
import { SelectedWordsBar } from "./SelectedWordsBar";

export const contribution = {
  id: "selected-words",
  order: 60,
  place: "overlay",
  Mount: SelectedWordsBar,
} satisfies ShellMountContribution;
