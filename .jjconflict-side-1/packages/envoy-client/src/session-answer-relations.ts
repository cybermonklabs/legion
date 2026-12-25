import type { SessionAnswerRelation } from "@legion/contracts";

const RELATION_PHRASES: Readonly<Record<SessionAnswerRelation, string>> = {
  answered_your_ask: "answered your ask",
  answered_an_ask: "answered an ask",
  declined_your_ask: "declined to answer your ask",
  declined_an_ask: "declined to answer an ask",
  replied_on_your_ask: "replied on your ask",
  replied_in_a_comment_thread: "replied in a comment thread",
  commented_on_a_document: "commented on a document",
  commented_on_an_issue: "commented on an issue",
  mentioned_you: "mentioned you",
  sent_you_a_message: "sent you a message",
  replied_to_your_message: "replied to your message",
};

function isSessionAnswerRelation(value: string): value is SessionAnswerRelation {
  return Object.hasOwn(RELATION_PHRASES, value);
}

export function sessionAnswerRelationPhrase(relation: string): string {
  return isSessionAnswerRelation(relation) ? RELATION_PHRASES[relation] : relation;
}
