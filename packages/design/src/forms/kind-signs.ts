export const KIND_SIGNS = {
  agent: "M3 5 h10 v9 h-10 Z M8 5 v-3 M6 9 v1 M10 9 v1",
  approval: "m8 1.5 5 2V8c0 3-5 6.5-5 6.5S3 11 3 8V3.5l5-2Zm-2.5 6L7.5 10 11 6",
  callout: "M2 3 h12 v8 h-5 l-3 4 v-4 h-4 Z",
  check: "M2 8 l4 5 l8 -11",
  "child-issue": "M3 2 v8 a3 3 0 0 0 3 3 h7 M10 10 l3 3 l-3 3",
  comment: "M2 3 h12 v8 h-7 l-5 4 Z",
  component: "M2 5 h12 v9 h -12 Z M5 2 v3 M11 2 v3",
  conclusion: "M8 1 a5 5 0 1 0 0.01 0 Z M5.5 10 l -1.5 5 l4 -2 l4 2 l -1.5 -5",
  decision: "M8 1 L15 5 v6 L8 15 L1 11 V5 Z",
  document: "M3 1 h7 l3 3 v11 h-10 Z",
  file: "M4 1.5h5l3 3v10H4v-13ZM9 2v3h3",
  handoff: "M1 8 h10 M8 4 l4 4 l-4 4 M14 2 v12",
  image: "M2 3 h12 v10 h-12 Z M2 11 l4 -4 l3 3 l2 -2 l3 3",
  issue: "M8 1 a7 7 0 1 0 0.01 0 Z",
  message: "M1 4 h14 v8 h-14 Z M1 4 l7 5 l7 -5",
  "plan-role": "M2 2 h12 v12 h-12 Z M8 4.5 a1.5 1.5 0 1 0 0.01 0 Z M5 12 a3 2.5 0 0 1 6 0",
  "plan-task": "M2 2 h12 v12 h-12 Z M5 8 h6",
  question: "M8 1 L15 8 L8 15 L1 8 Z",
  reading: "M1 3 h5 l2 2 l2 -2 h5 v10 h-5 l-2 2 l-2 -2 h-5 Z M8 5 v10",
  requirement: "M3 1 h10 v14 l-5 -4 l-5 4 Z",
  result: "M8 2 l2 4 l4 1 l-3 3 l1 4 l-4 -2 l-4 2 l1 -4 l-3 -3 l4 -1 Z",
  thread: "M2 2h9v6H6l-3 2V8H2V2Zm5 9h3l3 3v-3h1V6",
} as const satisfies Readonly<Record<string, string>>;

export type KindName = keyof typeof KIND_SIGNS;

const AUTHOR_SIGNS = {
  "author-agent": KIND_SIGNS.agent,
  "author-person": "M8 1.5 a2.5 2.5 0 1 0 0.01 0 Z M3 15 v-2 a5 4 0 0 1 10 0 v2 Z",
  "author-unknown": "M5 6 a3 3 0 1 1 3 3 v2 M8 13.5 v1",
} as const;

export const SIGNS = { ...KIND_SIGNS, ...AUTHOR_SIGNS } as const;

export type SignName = keyof typeof SIGNS;

export function isSignName(name: string): name is SignName {
  return Object.hasOwn(SIGNS, name);
}
