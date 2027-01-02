/** @stack stub the row reads the built stylesheet on a synthetic DOM and asks the API nothing. */
import { expect, type Page, test } from "@playwright/test";

import {
  pageHairBorder,
  pagePaperBg,
  pageRowHoverBg,
  pageStateText,
  pageWaitingChip,
} from "../web/src/theme/classes";
import {
  pageInkFill,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../web/src/theme/shell-classes";

const PARTS = ["popup", "control", "appPart", "card", "controlInCard"] as const;
const CHOICE_BORDER = "border-choice";
type Part = (typeof PARTS)[number];

interface Place {
  readonly colours: Readonly<Record<Part, Readonly<Record<string, string>>>>;
  readonly choiceContrast: Readonly<Record<"popup" | "control", number>>;
  readonly ink: Readonly<Record<"popup" | "card", string>>;
}

interface Palettes {
  readonly app: Readonly<Record<string, string>>;
  readonly issue: Readonly<Record<string, string>>;
  readonly beside: Place;
  readonly inside: Place;
}

async function openStylesheet(page: Page): Promise<void> {
  await page.route(/\.js$/, (route) => route.abort());
  await page.goto("/");
}

async function readPalettes(page: Page): Promise<Palettes> {
  const issueClasses = {
    action: `${pageRowHoverBg} ${pageInkText}`,
    details: `border ${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
    failed: pageStateText.failed,
    field: `border ${pageHairBorder}`,
    frame: `${pagePaperBg} ${pageInkText}`,
    passed: pageStateText.passed,
    quiet: pageQuietText,
    send: pageInkFill,
    waiting: `border ${pageWaitingChip}`,
  };
  const palettes = await page.evaluate(
    ({ classes, choiceRole }) => {
      const roles = new Set<string>();
      const collect = (rules: CSSRuleList) => {
        for (const rule of rules) {
          if (rule instanceof CSSStyleRule) {
            for (const property of rule.style) {
              if (property.startsWith("--color-")) roles.add(property.slice("--color-".length));
            }
          }
          if (rule instanceof CSSGroupingRule) collect(rule.cssRules);
        }
      };
      for (const sheet of document.styleSheets) collect(sheet.cssRules);

      const part = (parent: Element, tag: string, className = "", marked = false) => {
        const element = document.createElement(tag);
        element.className = className;
        element.style.transition = "none";
        if (marked) element.dataset.palette = "page";
        parent.append(element);
        return element;
      };
      const coloursOf = (element: HTMLElement) =>
        Object.fromEntries(
          [...roles].map((role): [string, string] => {
            element.style.backgroundColor = `var(--color-${role})`;
            return [role, getComputedStyle(element).backgroundColor];
          })
        );
      const inkOf = (element: HTMLElement) => getComputedStyle(element).color;
      const issuePage = part(document.body, "div", classes.frame);
      const pageBackground = getComputedStyle(issuePage).backgroundColor;
      const pixel = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
      if (pixel === null) throw new Error("the browser cannot sample the choice outline");
      const app = coloursOf(part(document.body, "div"));
      const appOutline = app[choiceRole];
      if (appOutline === undefined)
        throw new Error(`stylesheet is missing required palette role ${choiceRole}`);
      pixel.fillStyle = "transparent";
      pixel.fillStyle = appOutline;
      pixel.fillRect(0, 0, 1, 1);
      const [, , , appAlpha = 0] = pixel.getImageData(0, 0, 1, 1).data;
      if (appAlpha === 0)
        throw new Error("application choice outline does not resolve to a visible color");
      const luminance = (context: CanvasRenderingContext2D) => {
        const [red = 0, green = 0, blue = 0, alpha = 0] = context.getImageData(0, 0, 1, 1).data;
        if (alpha !== 255) throw new Error("the issue paper must be opaque to measure contrast");
        const linear = (channel: number) => {
          const value = channel / 255;
          return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
        };
        return 0.2126 * linear(red) + 0.7152 * linear(green) + 0.0722 * linear(blue);
      };
      const contrastOnPaper = (outline: string | undefined) => {
        if (outline === undefined)
          throw new Error(`stylesheet is missing required palette role ${choiceRole}`);
        pixel.clearRect(0, 0, 1, 1);
        pixel.fillStyle = pageBackground;
        pixel.fillRect(0, 0, 1, 1);
        const paper = luminance(pixel);
        pixel.fillStyle = outline;
        pixel.fillRect(0, 0, 1, 1);
        const border = luminance(pixel);
        return (Math.max(border, paper) + 0.05) / (Math.min(border, paper) + 0.05);
      };
      const placeIn = (parent: Element) => {
        const popup = part(parent, "div", "text-text", true);
        const card = part(part(popup, "div", "contents text-text"), "article");
        const colours = {
          appPart: coloursOf(part(popup, "article")),
          card: coloursOf(card),
          control: coloursOf(part(popup, "button", "", true)),
          controlInCard: coloursOf(part(card, "button")),
          popup: coloursOf(popup),
        };
        return {
          colours,
          choiceContrast: {
            control: contrastOnPaper(colours.control[choiceRole]),
            popup: contrastOnPaper(colours.popup[choiceRole]),
          },
          ink: { card: inkOf(card), popup: inkOf(popup) },
        };
      };
      const details = getComputedStyle(part(issuePage, "button", classes.details));
      const field = getComputedStyle(part(issuePage, "input", classes.field));
      const quietInk = inkOf(part(issuePage, "span", classes.quiet));
      const failedInk = inkOf(part(issuePage, "span", classes.failed));
      const passedInk = inkOf(part(issuePage, "span", classes.passed));
      const waiting = getComputedStyle(part(issuePage, "span", classes.waiting));
      const send = getComputedStyle(part(issuePage, "button", classes.send));
      const action = part(issuePage, "button", classes.action);
      action.textContent = "Issue action";
      return {
        app,
        beside: placeIn(document.body),
        inside: placeIn(issuePage),
        issue: {
          accent: inkOf(action),
          "attention-text": waiting.color,
          "attention-tint": waiting.backgroundColor,
          "badge-danger-ink": pageBackground,
          "badge-danger-raised": failedInk,
          bg: pageBackground,
          border: details.borderTopColor,
          "border-strong": field.borderTopColor,
          danger: failedInk,
          disclosure: quietInk,
          "empty-state": quietInk,
          link: inkOf(issuePage),
          "ink-muted-strong": details.color,
          "on-primary": send.color,
          primary: send.backgroundColor,
          success: passedInk,
          surface: details.backgroundColor,
          "surface-recessed": pageBackground,
          text: inkOf(issuePage),
          "text-disabled": quietInk,
          "text-muted": details.color,
          "warning-line": waiting.borderTopColor,
        },
      };
    },
    { classes: issueClasses, choiceRole: CHOICE_BORDER }
  );
  const issueAction = page.getByRole("button", { exact: true, name: "Issue action" });
  await issueAction.hover();
  const hover = await issueAction.evaluate((button) => getComputedStyle(button).backgroundColor);
  return {
    ...palettes,
    issue: { ...palettes.issue, "surface-hover": hover, "surface-muted-strong": hover },
  };
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`in ${colorScheme} an element with the page's palette and a control in it take the issue page's colours, and an app part in it keeps the app's colours and ink @pr`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme });
    await openStylesheet(page);
    const { app, issue, ...places } = await readPalettes(page);
    for (const role of Object.keys(issue)) {
      expect(Object.hasOwn(app, role), `stylesheet is missing required palette role ${role}`).toBe(
        true
      );
    }
    const { [CHOICE_BORDER]: appChoice, ...appRoles } = app;
    const inPage = { ...appRoles, ...issue };
    for (const role of ["accent", "danger", "primary", "success", "text"]) {
      expect(issue[role], `the page's ${role} is the app's`).not.toBe(app[role]);
    }
    for (const [place, { colours, choiceContrast, ink }] of Object.entries(places)) {
      for (const part of PARTS) {
        const location = `${part} ${place} the page`;
        if (part === "popup" || part === "control") {
          const { [CHOICE_BORDER]: outline, ...roles } = colours[part];
          expect.soft(roles, location).toEqual(inPage);
          expect.soft(outline, `${location} uses the app choice outline`).not.toBe(appChoice);
          expect
            .soft(choiceContrast[part], `choice outline contrast on issue paper for ${location}`)
            .toBeGreaterThanOrEqual(3);
        } else {
          expect.soft(colours[part], location).toEqual(app);
        }
      }
      expect.soft(ink, `ink ${place} the page`).toEqual({ card: app.text, popup: issue.text });
    }
  });
}
