import type { Ask, AskUrgency, InboxThreadType, MyReplyRow } from "@legion/contracts";

import type { PriorityView } from "../issue/issue-priority";
import type { AssignFacts } from "./AssignToMe";
import type { HeadMoreFacts } from "./head-more";
import type { InboxListRow } from "./list-row";

export interface HeadIssue {
  readonly document?:
    | {
        readonly elementTiming: string | undefined;
        readonly look: "control" | "text";
        readonly name: string | undefined;
        readonly project: string;
        readonly slug: string;
        readonly to?: string | undefined;
      }
    | undefined;
  readonly issue?:
    | {
        readonly elementTiming: string | undefined;
        readonly issueKey: string;
        readonly title: string;
        readonly to?: string | undefined;
      }
    | undefined;
  readonly session?:
    | {
        readonly elementTiming: string;
        readonly name: string;
        readonly to: string;
      }
    | undefined;
}

type MarkPress = (id: string, range: boolean) => void;

export type HeadMark =
  | {
      readonly id: string;
      readonly kind: "ask";
      readonly marked: boolean;
      readonly name: string;
      readonly onMark: MarkPress;
    }
  | {
      readonly kind: "thread";
      readonly marked: boolean;
      readonly onMark: MarkPress;
      readonly row: InboxListRow;
      readonly thread: MyReplyRow;
    };

export interface HeadPriority {
  readonly chevron: boolean;
  readonly disabled: boolean;
  readonly issueKey: string;
  readonly priority: PriorityView;
}

export interface HeadSnooze {
  readonly askId: string;
  readonly label: string;
  readonly until: string | null;
}

export interface HeadPlaces {
  readonly actions: {
    readonly assign?: AssignFacts | undefined;
    readonly dismiss?: MyReplyRow | undefined;
    readonly more: HeadMoreFacts;
    readonly snooze?: HeadSnooze | undefined;
  };
  readonly flow: "line" | "wrap";
  readonly issue?: HeadIssue | undefined;
  readonly issueHeld?: boolean;
  readonly kind?:
    | {
        readonly compactInTightHead: "ask" | "thread" | undefined;
        readonly kind: InboxThreadType;
      }
    | undefined;
  readonly mark?: HeadMark | undefined;
  readonly replied?: string | undefined;
  readonly status?:
    | {
        readonly issue?: string | undefined;
        readonly record?: { readonly state: Ask["state"]; readonly word: string } | undefined;
      }
    | undefined;
  readonly urgency: {
    readonly priority?: HeadPriority | undefined;
    readonly word?: AskUrgency | undefined;
  };
}
