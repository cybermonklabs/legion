/** @stack stub the row reads the built stylesheet on a synthetic DOM and asks the API nothing. */
import { expect, type Page, test } from "@playwright/test";

const PAGE_COLOURS: Readonly<Record<string, string>> = {
  accent: "page-ink",
  bg: "page-paper",
  border: "page-line",
  "border-strong": "page-hair",
  danger: "page-failed",
  "empty-state": "page-quiet",
  "on-primary": "page-paper",
  primary: "page-ink",
  surface: "page-paper",
  "surface-hover": "page-mark",
  text: "page-ink",
  "text-disabled": "page-quiet",
  "text-muted": "page-muted",
};

const PARTS = ["popup", "control", "appPart", "card", "controlInCard"] as const;
type Part = (typeof PARTS)[number];

interface Place {
  readonly colours: Readonly<Record<Part, Readonly<Record<string, string>>>>;
  readonly ink: Readonly<Record<"popup" | "card", string>>;
}

interface Palettes {
  readonly app: Readonly<Record<string, string>>;
  readonly pageBackground: string;
  readonly beside: Place;
  readonly inside: Place;
}

async function openStylesheet(page: Page): Promise<void> {
  await page.route(/\.js$/, (route) => route.abort());
  await page.goto("/");
}

function readPalettes(page: Page): Promise<Palettes> {
  return page.evaluate(() => {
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
        [...roles].map((role) => {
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
    const issuePage = part(document.body, "div", "bg-page-paper text-page-ink");
    return {
      app: coloursOf(part(document.body, "div")),
      beside: placeIn(document.body),
      inside: placeIn(issuePage),
      pageBackground: getComputedStyle(issuePage).backgroundColor,
    };
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`in ${colorScheme} an element with the page's palette and a control in it take the issue page's colours, and an app part in it keeps the app's colours and ink @pr`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme });
    await openStylesheet(page);
    const { app, pageBackground, ...places } = await readPalettes(page);
    const inPage = Object.fromEntries(
      Object.entries(app).map(([role, colour]) => [role, app[PAGE_COLOURS[role] ?? role] ?? colour])
    );
    inPage["surface-recessed"] = pageBackground;
    for (const role of ["accent", "danger", "primary", "text"]) {
      expect(inPage[role], `the page's ${role} is the app's`).not.toBe(app[role]);
    }
    for (const [place, { colours, ink }] of Object.entries(places)) {
      for (const part of PARTS) {
        const marked = part === "popup" || part === "control";
        expect.soft(colours[part], `${part} ${place} the page`).toEqual(marked ? inPage : app);
      }
      expect.soft(ink, `ink ${place} the page`).toEqual({ card: app.text, popup: inPage.text });
    }
  });
}
