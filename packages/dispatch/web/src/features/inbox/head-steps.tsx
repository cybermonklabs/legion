import type { ReactNode } from "react";

import { dsGhostControl } from "../../components/design-controls";
import { useTooltips } from "../../components/tooltips";
import type { HeadSteps } from "./head-parts";
import { PANE_TIGHT_ICON } from "./pane-head-tight";
import { ItemStepButtons } from "./phone-controls";

function ListShape({ hidden }: { hidden: boolean }): ReactNode {
  return (
    <svg aria-hidden="true" className="size-4" fill="none" viewBox="0 0 16 16">
      <rect
        height="11"
        rx="1.5"
        stroke="currentColor"
        strokeWidth="1.25"
        width="13"
        x="1.5"
        y="2.5"
      />
      <path d="M6 2.5v11" stroke="currentColor" strokeWidth="1.25" />
      <path
        d={hidden ? "M9.25 6.25 11 8l-1.75 1.75" : "M11 6.25 9.25 8 11 9.75"}
        stroke="currentColor"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.25"
      />
    </svg>
  );
}

function ListToggle({ list }: { list: HeadSteps["list"] }): ReactNode {
  const tooltips = useTooltips();
  const name = list.hidden ? "Show the list" : "Hide the list";
  return (
    // biome-ignore lint/plugin/native-control: the pane head's ghost control (dsGhostControl: 28 px tall, 36 px on a coarse pointer), drawn as the head's other controls are, with its own list shape; the design IconButton draws a bordered square sized by the window's width, takes no className and has no list shape
    <button
      aria-label={name}
      className={`${dsGhostControl} ${PANE_TIGHT_ICON}`}
      data-inbox-list-toggle=""
      onClick={list.onToggle}
      title={tooltips ? name : undefined}
      type="button"
    >
      <ListShape hidden={list.hidden} />
    </button>
  );
}

export function HeadStepControls({ steps }: { steps: HeadSteps }): ReactNode {
  return (
    <span
      className="flex shrink-0 items-center gap-1 any-pointer-coarse:gap-3.5"
      data-pane-head-steps={steps.list.hidden ? "steps" : "list"}
    >
      {steps.list.hidden ? (
        <ItemStepButtons className={dsGhostControl} next={steps.next} previous={steps.previous} />
      ) : null}
      <ListToggle list={steps.list} />
    </span>
  );
}
