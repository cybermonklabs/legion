import { Menu } from "@base-ui/react/menu";
import type { ReactNode } from "react";

import {
  borderDefault,
  card,
  selectedCardBg,
  surfaceMutedBg,
  textMutedOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/classes";
import { INBOX_GROUP_BYS, INBOX_SHOWS, INBOX_SORTS } from "../refs/routes";
import { THREAD_ORDER_LABELS, THREAD_ORDERS } from "../threads/thread-order";
import { DIMENSION_LABELS } from "./grouping";
import type { ViewMenuProps } from "./ViewMenu";

/**
 * The spike of design Part 3, section 14, "The way in", step 1 (dispatch://INFRA-6758/spec#b-r-foundation):
 * the Inbox bar's **View** menu on Base UI's Menu, the primitive shadcn/ui builds on. It takes the
 * same props as today's `ViewMenu` and draws the same four radio groups; Base UI gives the menu
 * its roles, arrow keys, typeahead, Home and End, and the focus on open and on close.
 *
 * The build chooses one of the two with `VITE_VIEW_MENU=base-ui` (`ViewMenu.tsx`), so one
 * commit builds both and their bundles can be compared.
 */
export function ViewMenuBaseUi({
  group,
  onGroupChange,
  onOpenChange,
  onShowChange,
  onSortChange,
  onThreadOrderChange,
  open,
  show,
  sort,
  threadOrder,
}: ViewMenuProps): ReactNode {
  const sections = [
    {
      label: "Sort by",
      onChange: onSortChange,
      options: INBOX_SORTS.map((value) => ({
        label: value === "newest" ? "Newest first" : DIMENSION_LABELS[value],
        value,
      })),
      value: sort,
    },
    {
      label: "Group by",
      onChange: onGroupChange,
      options: INBOX_GROUP_BYS.map((value) => ({
        label:
          value === "none" ? "None" : value === "waiting-on" ? "Waiting on" : DIMENSION_LABELS[value],
        value,
      })),
      value: group,
    },
    {
      label: "Show",
      onChange: onShowChange,
      options: INBOX_SHOWS.map((value) => ({
        label: value === "dismissed" ? "Dismissed" : "Inbox",
        value,
      })),
      value: show,
    },
    {
      label: "Thread order",
      onChange: onThreadOrderChange,
      options: THREAD_ORDERS.map((value) => ({ label: THREAD_ORDER_LABELS[value], value })),
      value: threadOrder,
    },
  ] as const;
  return (
    <Menu.Root onOpenChange={(next) => onOpenChange(next)} open={open}>
      <Menu.Trigger
        className={`h-7 rounded-md border px-3 text-sm font-semibold ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`}
        data-inbox-view=""
      >
        View
      </Menu.Trigger>
      <Menu.Portal>
        <Menu.Positioner align="end" sideOffset={4}>
          <Menu.Popup
            aria-label="View"
            className={`z-50 max-h-96 w-64 overflow-auto rounded-lg border p-1 shadow-lg ${card} ${borderDefault}`}
          >
            {sections.map((section) => (
              <Menu.Group className="py-1" key={section.label}>
                <Menu.GroupLabel className={`px-2 pb-1 text-xs font-semibold ${textMutedOnCanvas}`}>
                  {section.label}
                </Menu.GroupLabel>
                <Menu.RadioGroup
                  onValueChange={(value) => (section.onChange as (next: string) => void)(value)}
                  value={section.value}
                >
                  {section.options.map((option) => (
                    <Menu.RadioItem
                      className={`flex h-7 cursor-pointer items-center gap-2 rounded px-2 text-sm outline-none data-[highlighted]:underline ${
                        option.value === section.value
                          ? `font-semibold ${selectedCardBg} ${textSecondaryOnSurface}`
                          : textSecondaryOnCanvas
                      }`}
                      closeOnClick={false}
                      data-inbox-view-choice={option.value}
                      key={option.value}
                      value={option.value}
                    >
                      <span className="inline-flex size-4 items-center justify-center">
                        <Menu.RadioItemIndicator>●</Menu.RadioItemIndicator>
                      </span>
                      {option.label}
                    </Menu.RadioItem>
                  ))}
                </Menu.RadioGroup>
              </Menu.Group>
            ))}
          </Menu.Popup>
        </Menu.Positioner>
      </Menu.Portal>
    </Menu.Root>
  );
}
