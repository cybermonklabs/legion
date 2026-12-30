import type { Envelope } from "@legion/contracts";
import type {
  SessionCallAnswer,
  SessionListChange,
  SessionListEnd,
  SessionListResult,
  SessionMailCopy,
  SessionMailGap,
  SessionMailPage,
  SessionMailRequest,
  SessionPlaces,
  SessionReceiptRequest,
  SessionRefuseRequest,
  SessionTopicGap,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";

export type SessionRequest =
  | {
      readonly verb: "list";
      readonly request:
        | Omit<SessionListChange, "request_id" | "presence">
        | Omit<SessionListEnd, "request_id">;
    }
  | { readonly verb: "mail"; readonly request: Omit<SessionMailRequest, "request_id"> }
  | { readonly verb: "receipt"; readonly request: Omit<SessionReceiptRequest, "request_id"> }
  | { readonly verb: "refuse"; readonly request: Omit<SessionRefuseRequest, "request_id"> };

export type SessionAnswer = SessionCallAnswer<
  SessionListResult | SessionMailPage | SessionPlaces | { readonly status: string }
>;

export type SessionItem =
  | { readonly kind: "message"; readonly mail: SessionMailCopy; readonly envelope: Envelope }
  | {
      readonly kind: "unreadable";
      readonly messageId: string;
      readonly reason:
        | { readonly kind: "newer_format"; readonly format?: number }
        | { readonly kind: "unreadable" };
    }
  | { readonly kind: "gap"; readonly gap: SessionMailGap; readonly followsSlept?: true };

export type ListRequest = Extract<SessionRequest, { verb: "list" }>["request"];

export interface TopicChange {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
  readonly wasFollowed?: true;
}

export interface ListAt {
  readonly logId: string;
  readonly listSeq: bigint;
}

export interface SessionNews {
  readonly answered: readonly string[];
  readonly changes?: readonly TopicChange[];
  readonly list?: {
    readonly topics: readonly string[];
    readonly leavesOut: readonly SessionTopicGap[];
    readonly at: ListAt;
  };
  readonly refused: readonly SessionTopicRefusal[];
  readonly takenOff: readonly { readonly topic: string; readonly reason: string }[];
  readonly takenOn: readonly {
    readonly topic: string;
    readonly reason: "move" | "changed_elsewhere";
  }[];
  readonly followsGone?: true;
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: true;
  readonly listAskIsOver?: true;
}

export function callKey(request: SessionRequest): string {
  return request.verb === "refuse"
    ? `refuse/${request.request.mailbox_id}/${request.request.seq}`
    : request.verb;
}
