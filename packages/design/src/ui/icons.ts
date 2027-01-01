const RING_6 = "M2 8a6 6 0 1 0 12 0a6 6 0 1 0-12 0";
const RING_5_5 = "M2.5 8a5.5 5.5 0 1 0 11 0a5.5 5.5 0 1 0-11 0";
const BOX =
  "M4 2.5h8A1.5 1.5 0 0 1 13.5 4v8a1.5 1.5 0 0 1-1.5 1.5H4A1.5 1.5 0 0 1 2.5 12V4A1.5 1.5 0 0 1 4 2.5z";

export const ICONS = {
  clock: [RING_6, "M8 4.75V8l2.25 1.5"],
  "chevron-down": ["M4.5 6.25 8 9.75l3.5-3.5"],
  more: ["M3.5 8h.01M8 8h.01M12.5 8h.01"],
  pin: ["M5 2h6v3l1.5 2v1H9v4.75L8 14.5l-1-1.75V8H3.5V7L5 5.5z"],
  order: ["M5 13V3M2.75 5.25 5 3l2.25 2.25M11 3v10M8.75 10.75 11 13l2.25-2.25"],
  plus: ["M8 3.2v9.6M3.2 8h9.6"],
  table: ["M2.4 3.2h11.2v9.6H2.4zM2.4 6.4h11.2M6.4 3.2v9.6M9.6 3.2v9.6"],
  assign: [
    "M4 5.5a2.5 2.5 0 1 0 5 0a2.5 2.5 0 1 0-5 0",
    "M2 13.5c.6-2.3 2.4-3.5 4.5-3.5s3.9 1.2 4.5 3.5M12.5 5v4M10.5 7h4",
  ],
  decline: [RING_5_5, "m4.25 11.75 7.5-7.5"],
  "close-issue": [RING_5_5, "m5.5 8.25 1.75 1.75 3.25-3.5"],
  copy: [
    "M6.4 5.6h4.8a.8.8 0 0 1 .8.8v6.4a.8.8 0 0 1-.8.8H6.4a.8.8 0 0 1-.8-.8V6.4a.8.8 0 0 1 .8-.8Z",
    "M4 10.4h-.8a.8.8 0 0 1-.8-.8V3.2a.8.8 0 0 1 .8-.8h6.4a.8.8 0 0 1 .8.8V4",
  ],
  "chevron-left": ["M9.75 4.5 6.25 8l3.5 3.5"],
  "chevron-right": ["M6.25 4.5 9.75 8l-3.5 3.5"],
  close: ["M4 4l8 8M12 4l-8 8"],
  menu: ["M2.5 4h11M2.5 8h11M2.5 12h11"],
  reply: ["M6.4 4 2.8 7.6 6.4 11.2M3.2 7.6h6a3.6 3.6 0 0 1 3.6 3.6V12.8"],
  search: ["M7 12a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM10.5 10.5 14 14"],
  dots: [
    "M1.5 8a1.5 1.5 0 1 0 3 0a1.5 1.5 0 1 0-3 0z",
    "M6.5 8a1.5 1.5 0 1 0 3 0a1.5 1.5 0 1 0-3 0z",
    "M11.5 8a1.5 1.5 0 1 0 3 0a1.5 1.5 0 1 0-3 0z",
  ],
  funnel: ["M1.5 2h13l-5 6.2V13l-3 1.5V8.2z"],
  info: [
    "M8 1a7 7 0 1 0 0 14A7 7 0 0 0 8 1zm0 1.5a5.5 5.5 0 1 1 0 11 5.5 5.5 0 0 1 0-11z",
    "M8 7a.75.75 0 0 1 .75.75v3a.75.75 0 0 1-1.5 0v-3A.75.75 0 0 1 8 7z",
    "M8.9 5A.9.9 0 0 1 8 5.9.9.9 0 0 1 7.1 5 .9.9 0 0 1 8 4.1.9.9 0 0 1 8.9 5z",
  ],
  sliders: [
    "M1.5 3.25h13v1.5h-13zm0 4h13v1.5h-13zm0 4h13v1.5h-13z",
    "M7 4A2 2 0 0 1 5 6 2 2 0 0 1 3 4 2 2 0 0 1 5 2 2 2 0 0 1 7 4z",
    "M13 8A2 2 0 0 1 11 10 2 2 0 0 1 9 8 2 2 0 0 1 11 6 2 2 0 0 1 13 8z",
    "M9 12A2 2 0 0 1 7 14 2 2 0 0 1 5 12 2 2 0 0 1 7 10 2 2 0 0 1 9 12z",
  ],
  "triangle-right": ["M5 4l6 4-6 4z"],
  "triangle-down": ["M12 5 8 11 4 5z"],
  check: ["m3.25 8.5 3 3 6.5-7"],
  "check-box": [BOX, "m5.25 8.25 1.9 1.9 3.6-4.15"],
  grip: [
    "M4.5 3.5a1.25 1.25 0 1 0 2.5 0a1.25 1.25 0 1 0-2.5 0z",
    "M9 3.5a1.25 1.25 0 1 0 2.5 0a1.25 1.25 0 1 0-2.5 0z",
    "M4.5 8a1.25 1.25 0 1 0 2.5 0a1.25 1.25 0 1 0-2.5 0z",
    "M9 8a1.25 1.25 0 1 0 2.5 0a1.25 1.25 0 1 0-2.5 0z",
    "M4.5 12.5a1.25 1.25 0 1 0 2.5 0a1.25 1.25 0 1 0-2.5 0z",
    "M9 12.5a1.25 1.25 0 1 0 2.5 0a1.25 1.25 0 1 0-2.5 0z",
  ],
  pencil: ["M11 2.75 13.25 5 5.5 12.75 2.5 13.5l.75-3z", "m9.5 4.25 2.25 2.25"],
  "arrow-up-right": ["M4.75 11.25 11.25 4.75M5.75 4.75h5.5v5.5"],
  warning: ["M8 2.25 14.25 13.25H1.75z", "M8 6.5v3M8 11.5h.01"],
  rows: [BOX, "M2.5 6.25h11M2.5 9.75h11"],
  "square-plus": [BOX, "M8 5.25v5.5M5.25 8h5.5"],
  shift: ["M8 2.75 13.25 8H10.5v5.25h-5V8H2.75z"],
} as const satisfies Readonly<Record<string, readonly string[]>>;

export type IconName = keyof typeof ICONS;

export const ICON_NAMES = Object.keys(ICONS) as readonly IconName[];

export const OWN_STROKE: Readonly<Partial<Record<IconName, number>>> = { more: 2.25, pin: 1.25 };

export const SOLID_ICONS: ReadonlySet<IconName> = new Set([
  "dots",
  "funnel",
  "grip",
  "info",
  "sliders",
  "triangle-down",
  "triangle-right",
]);
