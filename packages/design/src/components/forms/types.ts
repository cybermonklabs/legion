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
}

export interface PersonValue {
  readonly kind: "person" | "agent" | "role" | "unknown";
  readonly name?: string;
  readonly href?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly avatarUrl?: string;
  readonly status?: StatusValue;
}

export interface KindValue {
  readonly kind: string;
  readonly word: string;
}

export interface TimeValue {
  readonly relative: string;
  readonly compact?: string;
  readonly full: string;
  readonly dateTime?: string;
}
