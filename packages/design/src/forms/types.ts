import type { MouseEventHandler } from "react";
import type { KindName } from "./kind-signs";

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
  readonly urgencyDataAttributes?: Readonly<Record<`data-${string}`, string>>;
}

export interface PersonValue {
  readonly kind: "person" | "agent" | "role" | "unknown";
  readonly name?: string;
  readonly initials?: string;
  readonly reader?: boolean;
  readonly href?: string;
  readonly avatarUrl?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly containerDataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly status?: StatusValue;
  readonly statusDescription?: string;
  readonly attribution?: {
    readonly text: string;
    readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
  };
  readonly tooltip?: string;
  readonly onNavigate?: MouseEventHandler<HTMLAnchorElement>;
}

export interface KindValue {
  readonly kind: KindName;
  readonly word: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
}

export interface TimeValue {
  readonly relative: string;
  readonly compact?: string;
  readonly full?: string;
  readonly dateTime?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
}
