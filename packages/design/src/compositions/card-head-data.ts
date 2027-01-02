import type { MouseEvent } from "react";
import type { PriorityLevel, UrgencyLevel } from "../forms/types";
import type { CheckboxProps } from "../ui/Checkbox";
import type { IconButtonProps } from "../ui/IconButton";
import type { PickerTriggerProps } from "../ui/PickerTrigger";
import type { SignProps } from "../ui/Sign";

export const CARD_HEADER_PLACES = [
  "mark",
  "priority",
  "urgency",
  "status",
  "replied",
  "issue",
  "actions",
  "assign",
  "snooze",
  "dismiss",
  "pin",
  "more",
  "kind",
  "note",
  "who",
  "time",
] as const;
export type CardHeaderPlace = (typeof CARD_HEADER_PLACES)[number];

export type CardHeaderPart =
  | CardHeaderPlace
  | "assignButton"
  | "controls"
  | "copied"
  | "dismissButton"
  | "glyph"
  | "head"
  | "issueKey"
  | "issueLink"
  | "issueStatus"
  | "kindWord"
  | "level"
  | "line"
  | "list"
  | "noteRetry"
  | "pinButton"
  | "record"
  | "second"
  | "snoozeRoom"
  | "snoozeSizes"
  | "snoozed"
  | "source"
  | "sourceLink"
  | "unsnooze"
  | "until";

export type Palette = "page" | undefined;
type Attributes = Readonly<Record<`data-${string}`, string>>;
export type CardHeaderMarks = Readonly<Partial<Record<CardHeaderPart, Attributes | undefined>>>;

export interface CardHeaderLink {
  readonly href: string;
  readonly onFollow?: ((event: MouseEvent<HTMLAnchorElement>) => void) | undefined;
}

export type CardHeaderIssue = CardHeaderLink & {
  readonly elementTiming?: string | undefined;
} & (
    | { readonly kind: "issue"; readonly issueKey: string; readonly title: string }
    | {
        readonly kind: "document";
        readonly name?: string | undefined;
        readonly note: string;
        readonly project: string;
        readonly tall: boolean;
      }
    | { readonly kind: "session"; readonly name: string }
  );

export interface CardHeaderPress {
  readonly held?: boolean;
  readonly label: string;
  readonly name?: string;
  readonly onPress: (event: MouseEvent<HTMLButtonElement>) => void;
}

export interface CardHeaderList {
  readonly button: Omit<
    PickerTriggerProps,
    "children" | "look" | "sizing" | "wordsId" | "wordsTitle"
  >;
  readonly name: string;
  readonly nameId: string;
  readonly shownId: string;
}

export interface CardHeaderPriority {
  readonly chevron: boolean;
  readonly description?: { readonly id: string; readonly words: string } | undefined;
  readonly level: PriorityLevel;
  readonly list: CardHeaderList;
  readonly source?:
    | (CardHeaderLink & { readonly word: string; readonly issueKey: string })
    | undefined;
  readonly waits: boolean;
}

export interface CardHeaderTime {
  readonly dateTime: string;
  readonly short?: string | undefined;
  readonly title?: string | undefined;
  readonly words: string;
}

export type CardHeaderSnooze = {
  readonly hint: string;
  readonly says?: string | undefined;
  readonly until: "cleared" | CardHeaderTime | null;
  readonly word: string;
} & (
  | { readonly list: CardHeaderList; readonly press?: never }
  | { readonly list?: never; readonly press: Omit<CardHeaderPress, "label"> }
);

export interface CardHeaderMore {
  readonly button: Omit<IconButtonProps, "count" | "fill" | "icon" | "label" | "title" | "variant">;
  readonly copied: boolean;
  readonly name: string;
}

export interface CardHeaderActions {
  readonly assign?: CardHeaderPress | undefined;
  readonly dismiss?: CardHeaderPress | undefined;
  readonly more?: CardHeaderMore | undefined;
  readonly pin?: (CardHeaderPress & { readonly pressed: boolean }) | undefined;
  readonly snooze?: CardHeaderSnooze | undefined;
}

export type CardHeaderNote =
  | {
      readonly alert: boolean;
      readonly id: string;
      readonly kind: "refused";
      readonly discard?: CardHeaderPress | undefined;
      readonly retry?: CardHeaderPress | undefined;
      readonly words: string;
    }
  | {
      readonly id: string;
      readonly kind: "uncopied";
      readonly text: string;
    };

export interface CardHeaderProps {
  readonly actions?: CardHeaderActions | undefined;
  readonly flow?: "line" | "wrap" | undefined;
  readonly issue?: CardHeaderIssue | undefined;
  readonly issueWaits?: boolean | undefined;
  readonly kind?:
    | {
        readonly signOnlyUnder?: "22rem" | "30rem" | undefined;
        readonly sign: SignProps["sign"];
        readonly word: string;
      }
    | undefined;
  readonly mark?:
    | Pick<CheckboxProps, "checked" | "label" | "onCheckedChange" | "onPointerDown">
    | undefined;
  readonly marks?: CardHeaderMarks;
  readonly noteOver?: string;
  readonly notes?: readonly CardHeaderNote[] | undefined;
  readonly onLineResize?: (line: HTMLElement) => void;
  readonly palette?: Palette;
  readonly place?: "card" | "pane" | "reading" | undefined;
  readonly priority?: CardHeaderPriority | undefined;
  readonly replied?: string | undefined;
  readonly status?:
    | {
        readonly issue?: { readonly state: string; readonly word: string } | undefined;
        readonly record?: string | undefined;
      }
    | undefined;
  readonly urgency?: UrgencyLevel | undefined;
}
