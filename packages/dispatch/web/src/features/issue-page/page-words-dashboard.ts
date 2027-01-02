import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_DECLINE_WORDS,
  ASK_FORM_WORDS,
  ASK_HAND_ON_WORDS,
  ASK_LINE_WORDS,
  ASK_LINK_WORDS,
  ASK_MENU_WORDS,
  ASK_RECORD_WORDS,
  ASK_SHARED_WORDS,
  REWRITE_INSTRUCTIONS_WORDS,
} from "../ask-body/ask-body-words";
import {
  DECISION_ACT_WORDS,
  DECISION_KIND_WORDS,
  DECISION_LINE_WORDS,
  DECISION_LINK_WORDS,
  DECISION_STATE_WORDS,
} from "../decision-card/decision-card-words";
import { freeze } from "./page-structure";
import type { PartWords } from "./page-words-parts";

export const DASHBOARD_WORDS = freeze({
  name: "Dashboard",
  parts: {
    agents: "Agents at work",
    phase: "Phase",
    progress: "Progress",
    waiting: "Waiting on you",
  },
  waiting_unreadable: "Could not load what waits on you.",
  next_five: "Show the next five",
  left: "left",
  tiles: {
    children: "Children done",
    met: "Statements met",
    passed: "Checks passed",
    questions: "Questions waiting on others",
  },
  next_twenty: "Show the next 20",
  next_twenty_busy: "Loading the next 20",
  thread_link: "Open the whole thread",
} as const);

export const PHASE_WORDS = freeze({
  steps: {
    admitted: "Admitted",
    planning: "Planning",
    implementing: "Implementing",
    testing: "Testing",
    reviewing: "Reviewing",
    accepting: "Accepting",
    retro: "Retro",
    merging: "Merging",
  },
  awaiting_person: "Waiting on a person",
  awaiting_children: "Waiting on children",
  integrating: "Integrating",
  verifying: "Verifying",
  held: "Held",
  step: "At a plan role's step",
  another: "In another phase",
} as const);

export const ROLE_STATE_WORDS = freeze({
  another: "in another state",
  failed: "failed",
  idle: "idle",
  in_turn: "in a turn",
  paused: "paused",
  starting: "starting",
} as const);

const { unsent_after_answer, unsent_answer, ...cardWords } = ASK_CARD_WORDS;
const { diff_failed, diff_loading, ...approvalWords } = ASK_APPROVAL_WORDS;
const {
  answering,
  changed,
  clarification_failed,
  refused,
  saving,
  sending,
  stopped: answerStopped,
  ...formWords
} = ASK_FORM_WORDS;
const { failed: handOnFailed, handing_on, ...handOnWords } = ASK_HAND_ON_WORDS;
const {
  again: declineAgain,
  declining,
  failed: declineFailed,
  stopped: declineStopped,
  ...declineWords
} = ASK_DECLINE_WORDS;
const { hand_on_refused, rewrite_refused, ...menuWords } = ASK_MENU_WORDS;
const { keeping, sending_change, stopped: decisionStopped, ...actWords } = DECISION_ACT_WORDS;

const ASK_BODY_WORDS = freeze({
  approval: approvalWords,
  card: cardWords,
  decline: declineWords,
  form: formWords,
  hand_on: handOnWords,
  line: ASK_LINE_WORDS,
  link: ASK_LINK_WORDS,
  menu: menuWords,
  record: ASK_RECORD_WORDS,
  urgency: { ...ASK_SHARED_WORDS.urgency },
} as const);

const ASK_BODY_ANSWERS = freeze({
  approval: { diff_failed, diff_loading },
  card: { unsent_after_answer, unsent_answer },
  decline: { again: declineAgain, declining, failed: declineFailed, stopped: declineStopped },
  form: {
    answering,
    changed,
    clarification_failed,
    refused,
    saving,
    sending,
    stopped: answerStopped,
  },
  hand_on: { failed: handOnFailed, handing_on },
  instructions: REWRITE_INSTRUCTIONS_WORDS,
  menu: { hand_on_refused, rewrite_refused },
} as const);

const DECISION_CARD_WORDS = freeze({
  act: actWords,
  kind: DECISION_KIND_WORDS,
  line: DECISION_LINE_WORDS,
  link: DECISION_LINK_WORDS,
  state: DECISION_STATE_WORDS,
} as const);

const DECISION_CARD_ANSWERS = freeze({
  keeping,
  sending_change,
  stopped: decisionStopped,
} as const);

export default {
  add: {
    EMPTY_STATE_LINES: {
      dashboard: "Nothing waits on you.",
    },
  },
  unasked: [DASHBOARD_WORDS, PHASE_WORDS, ROLE_STATE_WORDS, ASK_BODY_WORDS, DECISION_CARD_WORDS],
  answers: [ASK_BODY_ANSWERS, DECISION_CARD_ANSWERS],
} as const satisfies PartWords;
