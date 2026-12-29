/** @stack stub the row reads the built stylesheet on a synthetic DOM and asks the API nothing. */
import { expect, type Page, test } from "@playwright/test";

import {
  pageField,
  pageHeaderControl,
  pagePaperBg,
  pageRowHoverBg,
  pageSend,
  pageStateText,
} from "../web/src/theme/classes";
import { pageInkText, pageQuietText } from "../web/src/theme/shell-classes";

const PARTS = ["popup", "control", "appPart", "card", "controlInCard"] as const;
type Part = (typeof PARTS)[number];

interface Place {
  readonly colours: Readonly<Record<Part, Readonly<Record<string, string>>>>;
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
    details: pageHeaderControl,
    failed: pageStateText.failed,
    field: `border ${pageField}`,
    frame: `${pagePaperBg} ${pageInkText}`,
    quiet: pageQuietText,
    send: pageSend,
  };
  const palettes = await page.evaluate((classes) => {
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
    const placeIn = (parent: Element) => {
      const popup = part(parent, "div", "text-text", true);
      const card = part(part(popup, "div", "contents text-text"), "article");
      return {
        colours: {
          appPart: coloursOf(part(popup, "article")),
          card: coloursOf(card),
          control: coloursOf(part(popup, "button", "", true)),
          controlInCard: coloursOf(part(card, "button")),
          popup: coloursOf(popup),
        },
        ink: { card: inkOf(card), popup: inkOf(popup) },
      };
    };
    const issuePage = part(document.body, "div", classes.frame);
    const pageBackground = getComputedStyle(issuePage).backgroundColor;
    const details = getComputedStyle(part(issuePage, "button", classes.details));
    const field = getComputedStyle(part(issuePage, "input", classes.field));
    const quietInk = inkOf(part(issuePage, "span", classes.quiet));
    const failedInk = inkOf(part(issuePage, "span", classes.failed));
    const send = getComputedStyle(part(issuePage, "button", classes.send));
    const action = part(issuePage, "button", classes.action);
    action.textContent = "Issue action";
    return {
      app: coloursOf(part(document.body, "div")),
      beside: placeIn(document.body),
      inside: placeIn(issuePage),
      issue: {
        accent: inkOf(action),
        bg: pageBackground,
        border: details.borderTopColor,
        "border-choice": quietInk,
        "border-strong": field.borderTopColor,
        danger: failedInk,
        "empty-state": quietInk,
        "on-primary": send.color,
        primary: send.backgroundColor,
        surface: details.backgroundColor,
        "surface-recessed": pageBackground,
        text: inkOf(issuePage),
        "text-disabled": quietInk,
        "text-muted": details.color,
      },
    };
  }, issueClasses);
  const issueAction = page.getByRole("button", { exact: true, name: "Issue action" });
  await issueAction.hover();
  const hover = await issueAction.evaluate((button) => getComputedStyle(button).backgroundColor);
  return { ...palettes, issue: { ...palettes.issue, "surface-hover": hover } };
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
    const inPage = { ...app, ...issue };
    for (const role of ["accent", "danger", "primary", "text"]) {
      expect(issue[role], `the page's ${role} is the app's`).not.toBe(app[role]);
    }
    for (const [place, { colours, ink }] of Object.entries(places)) {
      for (const part of PARTS) {
        const marked = part === "popup" || part === "control";
        expect.soft(colours[part], `${part} ${place} the page`).toEqual(marked ? inPage : app);
      }
      expect.soft(ink, `ink ${place} the page`).toEqual({ card: app.text, popup: issue.text });
    }
  });
}
