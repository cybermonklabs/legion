import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { findColors } from "@legion/design/checks/css-colors";
import {
  DARK_SCHEME_PRELUDE,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";
import { Button } from "@legion/design/components/Button";
import { CARD_HEADER_PLACES, CardHeader } from "@legion/design/components/CardHeader";
import { Field } from "@legion/design/components/Field";
import { FoundationChip } from "@legion/design/components/FoundationChip";
import { Attribution } from "@legion/design/components/forms/Attribution";
import { Kind } from "@legion/design/components/forms/Kind";
import { IssueLink, Link } from "@legion/design/components/forms/Link";
import { Person } from "@legion/design/components/forms/Person";
import { Priority, Urgency } from "@legion/design/components/forms/Priority";
import { Status } from "@legion/design/components/forms/Status";
import { Time } from "@legion/design/components/forms/Time";
import {
  BUTTON_BASE_CLASS,
  buttonClassName,
  CHIP_CLASS,
  DIALOG_BACKDROP_CLASS,
  DIALOG_FRAME_CLASS,
  FIELD_ERROR_INPUT_CLASS,
  FIELD_ERROR_TEXT_CLASS,
  FIELD_INPUT_CLASS,
  FIELD_LABEL_CLASS,
  LIST_ROW_CLASS,
  MENU_ITEM_CLASS,
  MENU_LIST_CLASS,
  POPUP_SURFACE_CLASS,
} from "@legion/design/components/recipes";
import { CONTRAST_CHECKS, THEME_COLORS } from "@legion/design/theme/classes";
import { contrastRatio, oklchToSrgb8 } from "@legion/design/theme/contrast";
import * as palette from "@legion/design/theme/palette";
import {
  CORNER_RADII,
  FOCUS_RING,
  LAYERS,
  POPUP_SHAPE,
  SHEET_COLOR_ROLES,
  SHEET_COLORS,
  SHEET_CONTRAST_PAIRS,
  SIZES,
  SPACE_SCALE,
  TEXT_STYLES,
} from "@legion/design/theme/tokens";
import { render, screen, within } from "@testing-library/react";
import { createElement } from "react";

const css = readFileSync(new URL("../../css/tokens.css", import.meta.url), "utf8");
const blocks = topLevelBlocks(withoutComments(css));
const lightDeclarations = blocks
  .filter(({ prelude }) => /^@theme(?:\s+static)?$/.test(prelude.trim()))
  .flatMap(({ body }) => ruleDeclarations(body));
const darkDeclarations = blocks
  .filter(({ prelude }) => DARK_SCHEME_PRELUDE.test(prelude.trim()))
  .flatMap(({ body }) => topLevelBlocks(body))
  .filter(({ prelude }) => prelude.trim() === ":root")
  .flatMap(({ body }) => ruleDeclarations(body));

function cssValue(property: string, scheme: "light" | "dark" = "light"): string | undefined {
  const declarations = scheme === "light" ? lightDeclarations : darkDeclarations;
  const values = declarations.filter((declaration) => declaration.property === property);
  expect(values.length).toBeLessThanOrEqual(1);
  return values[0]?.value;
}

/** Independent sheet values: role, light hex/triple/pin, dark hex/triple/pin, and its job. */
const COLORS = [
  [
    "bg",
    "#ffffff",
    [1, 0, 0],
    "white",
    "#020618",
    [0.1298, 0.0425, 265.132],
    "sheet-bg-dark",
    "The page",
  ],
  [
    "surface",
    "#fafaf9",
    [0.9848, 0.0013, 106.423],
    "sheet-surface-light",
    "#0f172b",
    [0.2084, 0.0417, 266.359],
    "sheet-surface-dark",
    "A card, a pane, the sidebar",
  ],
  [
    "surface-hover",
    "#efedea",
    [0.9468, 0.0046, 78.298],
    "sheet-surface-hover-light",
    "#1d293d",
    [0.2799, 0.0408, 260.329],
    "sheet-surface-hover-dark",
    "A hovered or pressed surface",
  ],
  [
    "border",
    "#eceae7",
    [0.9378, 0.0046, 78.297],
    "sheet-border-light",
    "#1d293d",
    [0.2799, 0.0408, 260.329],
    "sheet-border-dark",
    "A rule or a card's edge, only where it separates",
  ],
  [
    "border-strong",
    "#78716c",
    [0.5534, 0.0116, 58.071],
    "sheet-border-strong-light",
    "#62748e",
    [0.5542, 0.046, 257.526],
    "sheet-border-strong-dark",
    "A control's boundary, visible in both schemes",
  ],
  [
    "text",
    "#1c1917",
    [0.2161, 0.0061, 56.043],
    "sheet-text-light",
    "#f1f5f9",
    [0.9683, 0.0069, 247.896],
    "sheet-text-dark",
    "The main text",
  ],
  [
    "text-muted",
    "#57534e",
    [0.4444, 0.0096, 73.639],
    "sheet-text-muted-light",
    "#90a1b9",
    [0.7038, 0.0402, 256.993],
    "sheet-text-muted-dark",
    "Secondary text",
  ],
  [
    "accent",
    "#1d4ed8",
    [0.4882, 0.2172, 264.376],
    "sheet-accent-light",
    "#51a2ff",
    [0.704, 0.1583, 253.627],
    "sheet-accent-dark",
    "Interactive emphasis: links, focus, selected item and unread mark",
  ],
  [
    "primary",
    "#155dfc",
    [0.5465, 0.2455, 262.866],
    "sheet-primary",
    "#155dfc",
    [0.5465, 0.2455, 262.866],
    "sheet-primary",
    "Interactive emphasis on the primary action",
  ],
  [
    "on-primary",
    "#ffffff",
    [1, 0, 0],
    "white",
    "#ffffff",
    [1, 0, 0],
    "white",
    "Text on the primary action",
  ],
  [
    "attention",
    "#c2410c",
    [0.5534, 0.1739, 38.402],
    "sheet-attention-light",
    "#ffb86a",
    [0.8337, 0.1256, 67.192],
    "sheet-attention-dark",
    "Only what waits on the reader",
  ],
  [
    "attention-tint",
    "#fff7ed",
    [0.9796, 0.0158, 73.684],
    "sheet-attention-tint-light",
    "#441306",
    [0.2662, 0.0789, 35.913],
    "sheet-attention-tint-dark",
    "The one fill behind what waits on the reader",
  ],
  [
    "danger",
    "#b91c1c",
    [0.5054, 0.1905, 27.518],
    "sheet-danger-light",
    "#ff6467",
    [0.7022, 0.1892, 22.228],
    "sheet-danger-dark",
    "Only what is wrong now: failed, blocked, P0, Blocking",
  ],
  [
    "success",
    "#166534",
    [0.4479, 0.1083, 151.328],
    "sheet-success-light",
    "#05df72",
    [0.7914, 0.2091, 151.662],
    "sheet-success-dark",
    "Done, approved, passed",
  ],
  [
    "progress",
    "#806800",
    [0.5255, 0.1076, 92.923],
    "sheet-progress-light",
    "#ffb900",
    [0.829, 0.1712, 81.038],
    "sheet-progress-dark",
    "Work in progress, review and running",
  ],
  [
    "merged",
    "#7c3aed",
    [0.5413, 0.2466, 293.009],
    "sheet-merged-light",
    "#a684ff",
    [0.6989, 0.176, 294.115],
    "sheet-merged-dark",
    "A merged pull request",
  ],
] as const;

const pins = findColors(css);

describe("sheet colour roles", () => {
  test("exports exactly the sixteen sheet roles and only their swatches", () => {
    expect([...SHEET_COLOR_ROLES]).toEqual(COLORS.map(([role]) => role));
    expect(Object.keys(SHEET_COLORS)).toEqual([...SHEET_COLOR_ROLES]);
    const expectedNames = new Set(COLORS.flatMap(([, , , light, , , dark]) => [light, dark]));
    expect(
      Object.values(palette)
        .map(({ name }) => name)
        .sort()
    ).toEqual([...expectedNames].sort());
    expect(palette.WHITE).toBe(SHEET_COLORS["on-primary"].pair.light);
  });

  test.each(COLORS)(
    "%s has its exact values, round-trip and CSS pins",
    (role, lightHex, lightOklch, lightPin, darkHex, darkOklch, darkPin, job) => {
      const color = SHEET_COLORS[role];
      expect(color.job).toBe(job);
      expect(THEME_COLORS[role]).toBe(color.pair);
      for (const [scheme, hex, [l, c, h], pin] of [
        ["light", lightHex, lightOklch, lightPin],
        ["dark", darkHex, darkOklch, darkPin],
      ] as const) {
        expect(color[scheme]).toBe(hex);
        expect(color.pair[scheme].name).toBe(pin);
        expect(color.pair[scheme].oklch).toEqual({ l, c, h });
        expect(oklchToSrgb8(color.pair[scheme].oklch)).toEqual([
          Number.parseInt(hex.slice(1, 3), 16),
          Number.parseInt(hex.slice(3, 5), 16),
          Number.parseInt(hex.slice(5, 7), 16),
        ]);
        const declaration = cssValue(`--color-${role}`, scheme);
        if (scheme === "dark" && lightHex === darkHex) {
          expect(declaration).toBeUndefined();
        } else {
          expect(declaration).toBe(hex);
        }
        const matchingPins = pins.filter(
          (use) => use.property === `--color-${role}` && use.literal === hex
        );
        expect(matchingPins).toHaveLength(1);
        expect(matchingPins[0]?.annotation).toBe(pin);
      }
    }
  );

  test("all CSS literals have exact sheet swatch pins, including the fixed dark rail", () => {
    const swatches = new Map(Object.values(palette).map((swatch) => [swatch.name, swatch]));
    for (const pin of pins) {
      expect(pin.notation).toBe("hex6");
      const swatch = swatches.get(pin.annotation ?? "");
      expect(swatch).toBeDefined();
      if (swatch === undefined) throw new Error(`Unknown sheet pin ${pin.annotation}`);
      expect(oklchToSrgb8(swatch.oklch)).toEqual([
        Number.parseInt(pin.literal.slice(1, 3), 16),
        Number.parseInt(pin.literal.slice(3, 5), 16),
        Number.parseInt(pin.literal.slice(5, 7), 16),
      ]);
    }
    expect(darkDeclarations.filter(({ property }) => property.startsWith("--color-"))).toHaveLength(
      14
    );
  });
});

describe("sheet type and geometry", () => {
  test.each([
    ["type-title", 20, 28, [600]],
    ["type-body", 14, 20, [400, 500]],
    ["type-prose", 14, 22, [400]],
    ["type-meta", 12, 16, [400, 600]],
  ] as const)(
    "%s retains its size, leading and allowed weights",
    (name, fontSize, lineHeight, weights) => {
      expect([
        TEXT_STYLES[name].fontSize,
        TEXT_STYLES[name].lineHeight,
        [...TEXT_STYLES[name].weights],
      ]).toEqual([fontSize, lineHeight, [...weights]]);
      expect(cssValue(`--${name}-size`)).toBe(`${fontSize}px`);
      expect(cssValue(`--${name}-line-height`)).toBe(`${lineHeight}px`);
      expect(cssValue(`--${name}-weight`)).toBe(String(weights[0]));
      const utilities = blocks.filter(({ prelude }) => prelude.trim() === `@utility ${name}`);
      expect(utilities).toHaveLength(1);
      expect(
        ruleDeclarations(utilities[0]?.body ?? "").map(({ property, value }) => [property, value])
      ).toEqual([
        ["font-size", `var(--${name}-size)`],
        ["line-height", `var(--${name}-line-height)`],
        ["font-weight", `var(--${name}-weight)`],
      ]);
    }
  );

  test("all six spacing steps and three corners match CSS", () => {
    expect(SPACE_SCALE).toEqual({ 1: 4, 2: 8, 3: 12, 4: 16, 6: 24, 8: 32 });
    expect(CORNER_RADII).toEqual({ control: 6, card: 8, full: 9999 });
    for (const [step, pixels] of Object.entries(SPACE_SCALE))
      expect(cssValue(`--space-${step}`)).toBe(`${pixels}px`);
    for (const [corner, pixels] of Object.entries(CORNER_RADII))
      expect(cssValue(`--radius-${corner}`)).toBe(`${pixels}px`);
  });

  test("sizes include pointer faces, target, identity, status, frame and checkbox geometry", () => {
    const expected = [
      ["controlFine", "control-fine", 28],
      ["controlCoarse", "control-coarse", 36],
      ["touchTarget", "touch-target", 44],
      ["mark", "mark", 16],
      ["markStroke", "mark-stroke", 1.5],
      ["avatar", "avatar", 20],
      ["slot", "slot", 20],
      ["indent", "indent", 28],
      ["statusPlaceHeight", "status-place-height", 40],
      ["statusPlaceMinWidth", "status-place-min-width", 180],
      ["contentEdge", "content-edge", 16],
      ["contentEdgeNarrow", "content-edge-narrow", 12],
      ["rowNarrow", "row-narrow", 900],
      ["checkboxMark", "checkbox-mark", 16],
      ["checkboxRadius", "checkbox-radius", 2],
      ["checkboxTouchRow", "checkbox-touch-row", 44],
    ] as const;
    for (const [key, token, pixels] of expected) {
      expect(SIZES[key]).toBe(pixels);
      expect(cssValue(`--size-${token}`)).toBe(`${pixels}px`);
    }
    expect(SIZES.contentNarrow).toBe(512);
    expect(cssValue("--size-content-narrow")).toBe("32rem");
    expect(Object.keys(SIZES).sort()).toEqual(
      [...expected.map(([key]) => key), "contentNarrow"].sort()
    );
  });

  test("the four layers have CSS values and named Tailwind utilities", () => {
    expect(LAYERS).toEqual({ popup: 400, modal: 500, popupInModal: 600, notice: 700 });
    for (const [key, name] of [
      ["popup", "popup"],
      ["modal", "modal"],
      ["popupInModal", "popup-modal"],
      ["notice", "notice"],
    ] as const) {
      expect(cssValue(`--z-${name}`)).toBe(String(LAYERS[key]));
      const utilities = blocks.filter(({ prelude }) => prelude.trim() === `@utility z-${name}`);
      expect(utilities).toHaveLength(1);
      expect(
        ruleDeclarations(utilities[0]?.body ?? "").map(({ property, value }) => [property, value])
      ).toEqual([["z-index", `var(--z-${name})`]]);
    }
  });

  test("focus, the inset editor exception and the popup use the sheet geometry", () => {
    expect(FOCUS_RING).toEqual({ width: 2, color: "accent", offset: 2, insetOffset: -4 });
    expect(cssValue("--focus-ring-width")).toBe("2px");
    expect(cssValue("--focus-ring-offset")).toBe("2px");
    expect(cssValue("--focus-ring-inset-offset")).toBe("-4px");
    expect(cssValue("--color-focus")).toBe("var(--color-accent)");
    expect(POPUP_SHAPE).toEqual({
      surface: "surface",
      border: "border",
      borderWidth: 1,
      radius: 8,
      shadow: {
        light: "0 8px 24px color-mix(in srgb, var(--color-backdrop) 12%, transparent)",
        dark: "0 8px 24px color-mix(in srgb, var(--color-backdrop) 40%, transparent)",
      },
    });
    expect(cssValue("--radius-card")).toBe(`${POPUP_SHAPE.radius}px`);
    expect(cssValue("--shadow-popup")).toBe(POPUP_SHAPE.shadow.light);
    expect(cssValue("--shadow-popup", "dark")).toBe(POPUP_SHAPE.shadow.dark);
  });
});

const EXPECTED_PAIRS: readonly (typeof SHEET_CONTRAST_PAIRS)[number][] = [
  ...(["text", "text-muted", "accent", "danger", "success", "progress", "merged"] as const).flatMap(
    (foreground) =>
      (["bg", "surface", "surface-hover"] as const).map((background) => ({
        foreground,
        background,
        minRatio: 4.5 as const,
      }))
  ),
  { foreground: "attention", background: "attention-tint", minRatio: 4.5 },
  { foreground: "on-primary", background: "primary", minRatio: 4.5 },
  { foreground: "border-strong", background: "bg", minRatio: 3 },
  { foreground: "border-strong", background: "surface", minRatio: 3 },
];

test("the contrast table contains exactly the sheet's twenty-five distinct role pairs", () => {
  expect(SHEET_CONTRAST_PAIRS).toHaveLength(25);
  expect(SHEET_CONTRAST_PAIRS).toEqual(EXPECTED_PAIRS);
  expect(
    new Set(SHEET_CONTRAST_PAIRS.map(({ foreground, background }) => `${foreground}/${background}`))
      .size
  ).toBe(25);
});

const SCHEME_PAIRS = SHEET_CONTRAST_PAIRS.flatMap((pair) =>
  (["light", "dark"] as const).map(
    (scheme) => [`${pair.foreground} on ${pair.background} (${scheme})`, pair, scheme] as const
  )
);

test.each(SCHEME_PAIRS)(
  "sheet contrast: %s",
  (_name, { foreground, background, minRatio }, scheme) => {
    const fg = SHEET_COLORS[foreground].pair;
    const bg = SHEET_COLORS[background].pair;
    expect(contrastRatio(fg[scheme].oklch, bg[scheme].oklch)).toBeGreaterThanOrEqual(minRatio);
    expect(CONTRAST_CHECKS).toContainEqual({
      description: `sheet: ${foreground} on ${background}`,
      foreground: fg,
      background: bg,
      minRatio,
    });
  }
);

/** The class names of a recipe or an element, one by one. */
function classesOf(className: string | null | undefined): string[] {
  return (className ?? "").split(/\s+/).filter(Boolean);
}

const TIME = {
  relative: "42 min ago",
  full: "11 December 2026, 09:30 UTC",
  dateTime: "2026-12-11T09:30:00Z",
} as const;

describe("sheet forms: the seven forms, with Time and Attribution", () => {
  test("Field: a 12 px label, a 14 px value on the input boundary, danger on refusal", () => {
    expect(TEXT_STYLES["type-meta"].fontSize).toBe(12);
    expect(TEXT_STYLES["type-body"].fontSize).toBe(14);
    expect(classesOf(FIELD_LABEL_CLASS)).toContain("type-meta");
    expect(classesOf(FIELD_INPUT_CLASS)).toEqual(
      expect.arrayContaining(["type-body", "rounded-control", "border", "border-border-strong"])
    );
    expect(classesOf(FIELD_ERROR_INPUT_CLASS)).toEqual(["border-danger"]);
    expect(classesOf(FIELD_ERROR_TEXT_CLASS)).toEqual(["type-meta", "text-danger"]);
    const view = render(
      createElement(Field, { label: "Assignee", readOnly: true, value: "No one" })
    );
    try {
      expect(screen.getByText("Assignee").className).toBe(FIELD_LABEL_CLASS);
      expect(screen.getByText("No one")).toHaveClass("type-body", "select-text");
    } finally {
      view.unmount();
    }
  });

  test("Status: a distinct 16 px state mark with its word, or the named mark alone", () => {
    expect(SIZES.mark).toBe(16);
    const view = render(createElement(Status, { value: { domain: "issue", state: "done" } }));
    try {
      const mark = view.container.querySelector("svg");
      expect(mark).toHaveClass("size-4");
      expect(mark).toHaveAttribute("aria-hidden", "true");
      expect(mark).toHaveAttribute("stroke-width", String(SIZES.markStroke));
      expect(screen.getByText("Done")).toBeVisible();
      view.rerender(
        createElement(Status, { value: { domain: "issue", state: "done" }, compact: true })
      );
      expect(screen.getByRole("img", { name: "Done" })).toHaveClass("size-4");
      view.rerender(
        createElement(Status, { value: { domain: "issue", state: "parked", word: "Parked" } })
      );
      expect(screen.getByText("Parked")).toBeVisible();
    } finally {
      view.unmount();
    }
  });

  test('Priority: "P0" to "P3" or "No priority", and urgency a separate word', () => {
    const view = render(createElement(Priority, { value: { level: 0 } }));
    try {
      for (const [level, word] of [
        [0, "P0"],
        [1, "P1"],
        [2, "P2"],
        [3, "P3"],
        [null, "No priority"],
      ] as const) {
        view.rerender(createElement(Priority, { value: { level } }));
        expect(screen.getByText(word)).toBeVisible();
      }
      view.rerender(createElement(Priority, { value: { level: 2, inheritedFrom: "INFRA-1196" } }));
      expect(screen.getByText("(INFRA-1196)")).toBeVisible();
      for (const [urgency, word, colour] of [
        ["blocking", "Blocking", "text-danger"],
        ["high", "High", "text-text"],
        ["medium", "Medium", "text-text-muted"],
        ["low", "Low", "text-text-muted"],
      ] as const) {
        view.rerender(createElement(Urgency, { value: urgency }));
        expect(screen.getByText(word)).toHaveClass("type-meta", colour);
      }
    } finally {
      view.unmount();
    }
  });

  test("Person: a round 20 px avatar for a person, a square 6 px one for an agent", () => {
    expect([SIZES.avatar, CORNER_RADII.control]).toEqual([20, 6]);
    expect(cssValue("--size-avatar")).toBe("20px");
    const view = render(createElement(Person, { value: { kind: "person", name: "Ada" } }));
    try {
      expect(view.container.querySelector('[aria-hidden="true"]')).toHaveClass(
        "size-[var(--size-avatar)]",
        "rounded-full"
      );
      expect(screen.getByText("Ada")).toBeVisible();
      view.rerender(createElement(Person, { value: { kind: "agent", name: "Legion" } }));
      expect(view.container.querySelector('[aria-hidden="true"]')).toHaveClass(
        "size-[var(--size-avatar)]",
        "rounded-control"
      );
      view.rerender(createElement(Person, { value: { kind: "unknown" } }));
      expect(screen.getByText("Author unknown")).toBeVisible();
    } finally {
      view.unmount();
    }
  });

  test("Kind: one neutral 16 px mark and its 12 px word at weight 600", () => {
    expect(TEXT_STYLES["type-meta"].weights).toContain(600);
    const view = render(createElement(Kind, { value: { kind: "question", word: "Question" } }));
    try {
      expect(view.container.querySelector("svg")).toHaveClass("size-4", "text-text-muted");
      expect(screen.getByText("Question")).toHaveClass(
        "type-meta",
        "font-semibold",
        "text-text-muted"
      );
    } finally {
      view.unmount();
    }
  });

  test("Link: accent text, underlined in prose; an issue's key and title in one link", () => {
    const view = render(createElement(Link, { href: "/docs", prose: true }, "the guide"));
    try {
      expect(screen.getByRole("link", { name: "the guide" })).toHaveClass(
        "text-accent",
        "underline"
      );
      view.rerender(createElement(Link, { href: "/docs" }, "the guide"));
      expect(screen.getByRole("link", { name: "the guide" })).toHaveClass(
        "text-accent",
        "no-underline",
        "hover:underline",
        "focus-visible:underline"
      );
      view.rerender(
        createElement(IssueLink, { href: "/issues/INFRA-1196", issueKey: "INFRA-1196", title: "T" })
      );
      expect(screen.getAllByRole("link")).toHaveLength(1);
      expect(screen.getByRole("link")).toHaveTextContent("INFRA-1196 T");
    } finally {
      view.unmount();
    }
  });

  test("Button: primary, secondary or ghost, 28 / 36 px tall, with a 6 px corner", () => {
    expect([SIZES.controlFine, SIZES.controlCoarse]).toEqual([28, 36]);
    expect(cssValue("--size-control-fine")).toBe("28px");
    expect(cssValue("--size-control-coarse")).toBe("36px");
    expect(cssValue("--radius-control")).toBe("6px");
    expect(classesOf(BUTTON_BASE_CLASS)).toEqual(
      expect.arrayContaining([
        "rounded-control",
        "type-body",
        "min-h-[var(--size-control-fine)]",
        "pointer-coarse:min-h-[var(--size-control-coarse)]",
      ])
    );
    expect(classesOf(buttonClassName({ variant: "primary" }))).toEqual(
      expect.arrayContaining(["bg-primary", "text-on-primary"])
    );
    expect(classesOf(buttonClassName({ variant: "secondary" }))).toEqual(
      expect.arrayContaining(["bg-surface", "text-text", "border-border-strong"])
    );
    expect(classesOf(buttonClassName({ variant: "ghost" }))).toEqual(
      expect.arrayContaining(["text-text", "hover:bg-surface-hover"])
    );
  });

  test("Time: how long ago in 12 px tabular figures, the full date as its tooltip", () => {
    const view = render(createElement(Time, { value: TIME }));
    try {
      const moment = screen.getByText(TIME.relative);
      expect(moment.tagName).toBe("TIME");
      expect(moment).toHaveClass("tabular-nums", "type-meta", "text-text-muted");
      expect(moment).toHaveAttribute("datetime", TIME.dateTime);
    } finally {
      view.unmount();
    }
  });

  test("Attribution: a person and a time on one 12 px line, with no header", () => {
    const view = render(
      createElement(Attribution, {
        prefix: "Moved by",
        person: { kind: "person", name: "Ada" },
        time: TIME,
      })
    );
    try {
      const line = view.container.firstElementChild;
      expect(line).toHaveClass("type-meta", "whitespace-nowrap", "text-text-muted");
      expect(line).toHaveTextContent("Moved by");
      expect(within(line as HTMLElement).getByText("Ada")).toBeVisible();
      expect(view.container.querySelector("header")).toBeNull();
    } finally {
      view.unmount();
    }
  });
});

const compositions = readFileSync(new URL("../../css/compositions.css", import.meta.url), "utf8");
const compositionBlocks = topLevelBlocks(withoutComments(compositions));

function compositionRule(prelude: string, scope = compositionBlocks): Record<string, string> {
  const found = scope.filter((block) => block.prelude === prelude);
  expect(found).toHaveLength(1);
  return Object.fromEntries(
    ruleDeclarations(found[0]?.body ?? "").map(({ property, value }) => [property, value])
  );
}

/** The cells of each line of a `grid-template-areas` value. */
function areaCells(value: string | undefined): string[][] {
  return [...(value ?? "").matchAll(/"([^"]*)"/g)].map(([, line]) =>
    (line ?? "").trim().split(/\s+/)
  );
}

/** The list-row form a menu item and a list row share. */
const LIST_ROW_FORM = ["rounded-control", "px-2", "py-1", "type-body", "text-text"];

describe("sheet controls: the eight controls of root R82", () => {
  test("Button: the shared recipe at the common size and corner", () => {
    const view = render(createElement(Button, null, "Save"));
    try {
      const button = screen.getByRole("button", { name: "Save" });
      expect(button.className).toBe(buttonClassName({ variant: "secondary" }));
      expect(classesOf(button.className)).toEqual(
        expect.arrayContaining(classesOf(BUTTON_BASE_CLASS))
      );
    } finally {
      view.unmount();
    }
  });

  test("Chip: the label form, a full radius at type-meta", () => {
    expect(CORNER_RADII.full).toBe(9999);
    expect(cssValue("--radius-full")).toBe("9999px");
    expect(classesOf(CHIP_CLASS)).toEqual(expect.arrayContaining(["rounded-full", "type-meta"]));
    const view = render(createElement(FoundationChip, { children: "Blocked" }));
    try {
      expect(screen.getByText("Blocked")).toHaveClass("rounded-full", "type-meta");
    } finally {
      view.unmount();
    }
  });

  test("Menu: the popup surface with list-row items", () => {
    expect(classesOf(MENU_LIST_CLASS)).toEqual(
      expect.arrayContaining(classesOf(POPUP_SURFACE_CLASS))
    );
    expect(classesOf(MENU_ITEM_CLASS)).toEqual(expect.arrayContaining(LIST_ROW_FORM));
    expect(classesOf(MENU_ITEM_CLASS)).toEqual(
      expect.arrayContaining(["hover:bg-surface-hover", "data-[highlighted]:bg-surface-hover"])
    );
  });

  test("Dialog: the popup surface and an 8 px card corner, over the modal layer", () => {
    expect(cssValue("--radius-card")).toBe("8px");
    expect(LAYERS.modal).toBe(500);
    expect(classesOf(DIALOG_FRAME_CLASS)).toEqual(
      expect.arrayContaining([
        "rounded-card",
        "border",
        "border-border",
        "bg-surface",
        "shadow-[var(--shadow-popup)]",
      ])
    );
    expect(classesOf(DIALOG_BACKDROP_CLASS)).toContain("z-modal");
  });

  test("Popover: the surface, a 1 px border, one shadow and an 8 px corner", () => {
    expect(POPUP_SHAPE).toMatchObject({ surface: "surface", border: "border", borderWidth: 1 });
    expect(classesOf(POPUP_SURFACE_CLASS)).toEqual(
      expect.arrayContaining([
        `bg-${POPUP_SHAPE.surface}`,
        "border",
        `border-${POPUP_SHAPE.border}`,
        "rounded-card",
        "shadow-[var(--shadow-popup)]",
      ])
    );
  });

  test("Field: a label, an edit box and the refusal's danger boundary and word", () => {
    const view = render(
      createElement(Field, { label: "Title", error: "Too long", defaultValue: "A title" })
    );
    try {
      const box = screen.getByRole("textbox", { name: "Title" });
      expect(box).toHaveAttribute("aria-invalid", "true");
      expect(box).toHaveClass("border-danger", "type-body", "rounded-control");
      expect(box).not.toHaveClass("border-border-strong");
      expect(screen.getByText("Too long")).toHaveClass("type-meta", "text-danger");
    } finally {
      view.unmount();
    }
  });

  test("List: the list-row form at type-body with the control corner", () => {
    expect(classesOf(LIST_ROW_CLASS)).toEqual(expect.arrayContaining(LIST_ROW_FORM));
    expect(classesOf(LIST_ROW_CLASS)).toEqual(
      expect.arrayContaining(["hover:bg-surface-hover", "data-[highlighted]:bg-surface-hover"])
    );
  });

  test("CardHeader: 12 px above and below, an 8 px line gap and a 16 px content edge", () => {
    expect([SPACE_SCALE[3], SPACE_SCALE[2], SIZES.contentEdge]).toEqual([12, 8, 16]);
    expect(SIZES.contentEdgeNarrow).toBe(12);
    const head = compositionRule(".design-card-header");
    expect(head["padding-block"]).toBe("var(--space-3)");
    expect(head["row-gap"]).toBe("var(--space-2)");
    expect(head["padding-inline"]).toBe("var(--size-content-edge)");
    const view = render(createElement(CardHeader));
    try {
      const places = [...view.container.querySelectorAll("[data-place]")];
      const names = places.map((place) => place.getAttribute("data-place"));
      expect(names).toEqual([...CARD_HEADER_PLACES]);
    } finally {
      view.unmount();
    }
  });
});

/** The head's lines of places, each a list of cells: at 32 rem or more, and below it. */
function headerAreas(): { wide: string[][]; narrow: string[][] } {
  const narrowBlock = compositionBlocks.find(
    ({ prelude }) => prelude === "@container card-header (width < 32rem)"
  );
  const inNarrow = topLevelBlocks(narrowBlock?.body ?? "");
  return {
    wide: areaCells(compositionRule(".design-card-header")["grid-template-areas"]),
    narrow: areaCells(compositionRule(".design-card-header", inNarrow)["grid-template-areas"]),
  };
}

describe("sheet card header: the seven places", () => {
  test.each([
    ["issue", "first, at the content edge of the first line", 0, 0, false],
    ["urgency", "after issue, on the first line", 0, 1, false],
    ["kind", "the first line's right end", 0, 0, true],
    ["who", "first on the second line", 1, 2, false],
    ["time", "after who, on its line", 1, 2, false],
    ["status", "after time, 40 px tall and at least 180 px wide", 1, 3, false],
    ["actions", "the second line's right end", 1, 3, true],
  ] as const)("place %s: %s", (place, _where, wideLine, narrowLine, rightEnd) => {
    const { wide, narrow } = headerAreas();
    const own = compositionRule(`.design-card-header-${place}`);
    expect(CARD_HEADER_PLACES).toContain(place);
    expect(own["grid-area"]).toBe(place);
    expect(wide.findIndex((cells) => cells.includes(place))).toBe(wideLine);
    expect(narrow.findIndex((cells) => cells.includes(place))).toBe(narrowLine);
    expect(wide[wideLine]?.at(-1) === place).toBe(rightEnd);
    expect<string | undefined>(own["justify-self"]).toBe(rightEnd ? "end" : undefined);
  });

  test("the places stand in the sheet's order on both arrangements", () => {
    const { wide, narrow } = headerAreas();
    const order = (lines: string[][]) => [...new Set(lines.flat())];
    expect(order(wide)).toEqual(["issue", "urgency", "kind", "who", "time", "status", "actions"]);
    expect([...CARD_HEADER_PLACES]).toEqual([
      "issue",
      "urgency",
      "kind",
      "who",
      "time",
      "status",
      "actions",
    ]);
    expect(order(narrow)).toEqual(["issue", "kind", "urgency", "who", "time", "status", "actions"]);
  });
});
