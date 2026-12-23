// The icon set: 16 px, a 1.5 px stroke, each icon the path data of a 16-unit box. The first icons
// are INFRA-6758's (packages/dispatch/web/src/components/design-controls.tsx on its foundation
// branch), each circle written as two arcs.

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
  question: [RING_6, "M6.25 5.75a1.75 1.75 0 1 1 2.9 1.3C8.4 7.7 8 8 8 9m0 2h.01"],
  "external-link": [
    "M9 2.5h4.5V7M13.5 2.5l-6 6",
    "M12.5 9v3.5a1 1 0 0 1-1 1h-8a1 1 0 0 1-1-1v-8a1 1 0 0 1 1-1H7",
  ],
  copy: [
    "M6.4 5.6h4.8a.8.8 0 0 1 .8.8v6.4a.8.8 0 0 1-.8.8H6.4a.8.8 0 0 1-.8-.8V6.4a.8.8 0 0 1 .8-.8Z",
    "M4 10.4h-.8a.8.8 0 0 1-.8-.8V3.2a.8.8 0 0 1 .8-.8h6.4a.8.8 0 0 1 .8.8V4",
  ],
} as const satisfies Readonly<Record<string, readonly string[]>>;

export type IconName = keyof typeof ICONS;

export const ICON_NAMES = Object.keys(ICONS) as readonly IconName[];

/** The stroke of an icon drawn as dots, wider so a dot reads at 16 px; every other icon's is
 *  1.5. */
export const DOT_STROKE: Readonly<Partial<Record<IconName, number>>> = { more: 2.25 };
