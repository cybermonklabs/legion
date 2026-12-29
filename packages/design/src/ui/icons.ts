const RING_6 = "M2 8a6 6 0 1 0 12 0a6 6 0 1 0-12 0";
const RING_5_5 = "M2.5 8a5.5 5.5 0 1 0 11 0a5.5 5.5 0 1 0-11 0";

export const ICONS = {
  clock: [RING_6, "M8 4.75V8l2.25 1.5"],
  "chevron-down": ["M4.5 6.25 8 9.75l3.5-3.5"],
  more: ["M3.5 8h.01M8 8h.01M12.5 8h.01"],
  order: ["M5 13V3M2.75 5.25 5 3l2.25 2.25M11 3v10M8.75 10.75 11 13l2.25-2.25"],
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
  "chevron-left": ["M10.5 3 5.5 8l5 5"],
  "chevron-right": ["M6.25 4.5 9.75 8l-3.5 3.5"],
  "chevron-up": ["M4.5 9.75 8 6.25l3.5 3.5"],
  close: ["M4 4l8 8M12 4l-8 8"],
  menu: ["M2.5 4h11M2.5 8h11M2.5 12h11"],
  search: ["M7 12a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM10.5 10.5 14 14"],
  reply: ["M6.4 4 2.8 7.6l3.6 3.6M3.2 7.6h6a3.6 3.6 0 0 1 3.6 3.6v1.6"],
  attach: [
    "M14.25 7.75 8.15 13.85a4 4 0 0 1-5.66-5.66l6.13-6.13a2.67 2.67 0 0 1 3.78 3.78l-6.13 6.13a1.33 1.33 0 0 1-1.89-1.89l5.66-5.66",
  ],
  sliders: [
    "M1.5 3.25h13v1.5h-13zm0 4h13v1.5h-13zm0 4h13v1.5h-13z",
    "M7 4A2 2 0 0 1 5 6 2 2 0 0 1 3 4 2 2 0 0 1 5 2 2 2 0 0 1 7 4z",
    "M13 8A2 2 0 0 1 11 10 2 2 0 0 1 9 8 2 2 0 0 1 11 6 2 2 0 0 1 13 8z",
    "M9 12A2 2 0 0 1 7 14 2 2 0 0 1 5 12 2 2 0 0 1 7 10 2 2 0 0 1 9 12z",
  ],
} as const satisfies Readonly<Record<string, readonly string[]>>;

export type IconName = keyof typeof ICONS;

export const ICON_NAMES = Object.keys(ICONS) as readonly IconName[];

export const DOT_STROKE: Readonly<Partial<Record<IconName, number>>> = { more: 2.25 };

export const SOLID_ICONS: ReadonlySet<IconName> = new Set(["sliders"]);
