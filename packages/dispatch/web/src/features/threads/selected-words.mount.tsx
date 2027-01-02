import type { ShellMountContribution } from "../../contributions/mount";
import { SelectedWordsBar } from "./SelectedWordsBar";

export const contribution = {
  id: "selected-words",
  Mount: SelectedWordsBar,
  order: 70,
  place: "overlay",
} satisfies ShellMountContribution;
