export const DECISION_KIND_WORDS = Object.freeze({
  agent: "Agent's decision",
  person: "A person's decision",
} as const);

export const DECISION_LINE_WORDS = Object.freeze({
  author_unknown: "Author unknown",
  unsure: "Unsure",
} as const);

export const DECISION_STATE_WORDS = Object.freeze({
  changed_by: "Changed by",
  kept_by: "Kept by",
  replaced: "Replaced",
  waiting_review: "Waiting for review",
} as const);

export const DECISION_LINK_WORDS = Object.freeze({
  changed_since: "Changed since",
  out_of_date: "out of date",
  statement: "A statement it shaped",
  the_ask: "The ask it answers",
} as const);

export const DECISION_ACT_WORDS = Object.freeze({
  cancel: "Cancel",
  change: "Change",
  change_blank: "Write your change first.",
  change_to: "Change to",
  keep: "Keep",
  keep_same_id:
    "This decision cannot be kept here yet: another document of this issue has a decision with the same id. Change still works.",
  keeping: "Keeping…",
  send_change: "Send change",
  sending_change: "Sending…",
  stopped: Object.freeze({
    change: "your change",
    change_anew: "Send posts it again as a new comment.",
    change_done: "posted",
    keep: Object.freeze({ after: "”", before: "the Keep of “" } as const),
    keep_anew: "Pressing Keep again sends a new Keep.",
    keep_done: "made",
  } as const),
  your_change: "Your change",
} as const);
