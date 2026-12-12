import type { MouseEventHandler } from "react";

/** Values supplied by a host; product contracts and vocabulary stay outside the design package. */
export type StatusDomain = "issue" | "check" | "ask" | "pull-request" | "agent" | "approval";

export interface StatusValue {
  readonly domain: StatusDomain;
  readonly state: string;
  readonly word?: string;
}

export type PriorityLevel = 0 | 1 | 2 | 3 | null;
export type UrgencyLevel = "blocking" | "high" | "medium" | "low";

export interface PriorityValue {
  readonly level: PriorityLevel;
  readonly inheritedFrom?: string;
  readonly urgency?: UrgencyLevel;
  /** Attributes on the urgency word, separate from the priority mark. */
  readonly urgencyDataAttributes?: Readonly<Record<`data-${string}`, string>>;
}

/** The name as the trigger of the panel an enclosing `PanelRoot` opens (`PanelTrigger.tsx`): a
 *  button named by the name, with the disclosure's chevron, inside the identity container after
 *  the live mark, carrying the person's `tooltip` itself. The person's `href` is then a link of
 *  its own after the attribution, outside the button, named by `hrefLabel`, which is also its
 *  tooltip; without `hrefLabel` or `href` there is no link. */
export interface PersonDisclosure {
  readonly hrefLabel?: string;
}

export interface PersonValue {
  readonly kind: "person" | "agent" | "role" | "unknown";
  readonly name?: string;
  readonly href?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly avatarUrl?: string;
  /** An agent's live state, drawn as a mark before its name: an agent reads as its state mark,
   *  its name and its attribution. */
  readonly status?: StatusValue;
  readonly attribution?: {
    readonly text: string;
    readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
  };
  readonly containerDataAttributes?: Readonly<Record<`data-${string}`, string>>;
  /** The name's tooltip, on the name itself (its link, its words or its panel's trigger), so a
   *  reader meets it after the live mark's. */
  readonly tooltip?: string;
  readonly statusDescription?: string;
  readonly onNavigate?: MouseEventHandler<HTMLAnchorElement>;
  readonly disclosure?: PersonDisclosure;
}

export interface KindValue {
  readonly kind: string;
  readonly word: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
}

export interface TimeValue {
  readonly relative: string;
  readonly compact?: string;
  readonly full: string;
  readonly dateTime?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
}
