import { expect, type Page } from "@playwright/test";
import * as api from "./api";
import { expectDesignAudits } from "./design-audits";
import { seedNavColumn } from "./nav-seed";
import { stubbed } from "./stub/stub-test";

declare global {
  interface Window {
    __walkSeen: Set<Element>;
    __walkFrame?: Element;
    __walkLast?: Element;
    __walkText: () => string[];
  }
}

export type DesignRoute = { name: string; path: string; focusRoots: readonly string[] };

export async function walkFocus(page: Page, route: DesignRoute) {
  await page.emulateMedia({forcedColors:"active"});
  expect(await page.evaluate(() => matchMedia("(forced-colors: active)").matches), "UNKNOWN: forced colors not active").toBe(true);
  const root = route.focusRoots.join(",");
  expect(root, `UNKNOWN: no focus root for ${route.name}`).not.toBe("");
  const initial = await page.evaluate(() => {
    const saved = () => [...document.querySelectorAll<HTMLElement>('[contenteditable="true"],textarea')]
      .filter(n=>!n.parentElement?.isContentEditable)
      .map(n=>n instanceof HTMLTextAreaElement?n.value:n.innerText);
    Object.assign(window, { __walkSeen: new Set<Element>(), __walkText: saved });
    return saved();
  });
  let checked = 0;
  let editor = -1;
  let lastChecked = -1;
  let editorChecked = false;
  let nextAfterEditor: string | undefined;
  let step = 0;
  for (; step < 400; step++) {
    const editing = await page.evaluate(() => document.activeElement instanceof HTMLTextAreaElement || (document.activeElement as HTMLElement)?.isContentEditable);
    if (editing) {
      const description = page.getByRole("textbox", { name: "Description", exact: true });
      if (await description.evaluateAll(nodes => nodes.includes(document.activeElement as HTMLElement))) {
        editor = step;
        editorChecked = lastChecked === step - 1 && lastChecked >= 0;
      }
      await page.keyboard.press("Control+m");
    }
    await page.keyboard.press("Tab");
    if (editing) {
      expect(await page.evaluate(() => document.activeElement !== window.__walkLast),
        "the editing surface retained focus after Control+M, Tab").toBe(true);
    }
    const outcome = await page.evaluate(({ selector, leavingEditor }) => {
      const state=window;
      const node=document.activeElement;
      const outlined = (el: Element) => {
        const css=getComputedStyle(el);
        return css.outlineStyle!=="none" && Number.parseFloat(css.outlineWidth)>=2;
      };
      const old=state.__walkFrame;
      if (old && !old.contains(node) && outlined(old)) throw new Error(`persistent outline: ${old.outerHTML.slice(0, 160)}`);
      delete state.__walkFrame;
      // The native editor exit can blur onto body before Tab reaches the next stop.
      if (!node || node === document.body) return leavingEditor ? "blur" : "complete";
      const label=`${node.getAttribute("role") ?? node.tagName}: ${node.getAttribute("aria-label") ?? node.textContent?.trim().slice(0,60)} ${node.outerHTML.slice(0,130)}`;
      if (state.__walkLast === node) throw new Error(`Tab kept focus: ${label}`);
      if (state.__walkSeen.values().next().value===node) return "complete";
      if (state.__walkSeen.has(node)) throw new Error(`focus cycle: ${label}`);
      state.__walkSeen.add(node);
      state.__walkLast=node;
      if (!node.closest(selector)) return "outside";
      let frame: Element | null = node;
      for(let parent=0;parent<4 && frame;parent++,frame=frame.parentElement) {
        if(outlined(frame)) {
          state.__walkFrame=frame;
          return "checked";
        }
      }
      throw new Error(`no focus outline: ${label}`);
    }, { selector: root, leavingEditor: editing });
    if(outcome==="complete") break;
    if (editor !== -1 && nextAfterEditor === undefined && outcome !== "blur") {
      nextAfterEditor = await page.evaluate(() => {
        const stop = document.activeElement;
        return stop?.getAttribute("aria-label") ?? stop?.textContent?.trim() ?? "";
      });
      expect(outcome, `first stop after Description: ${nextAfterEditor}`).toBe("checked");
    }
    if (outcome === "checked") {
      checked++;
      lastChecked = step;
    }
  }
  expect(step,`${route.name} did not finish`).toBeLessThan(400);
  expect(checked,`UNKNOWN: no focused stop in ${root}`).toBeGreaterThan(0);
  expect(await page.evaluate(() => window.__walkText())).toEqual(initial);
  console.log("DESIGN_FOCUS",route.name,checked,step,editor);
  return { checked, steps: step + 1, editor, editorChecked, nextAfterEditor };
}

export function designPageRows(routes: readonly DesignRoute[]) {
  const test=stubbed(()=>seedNavColumn(api));
  for(const route of routes) {
    for(const width of [1440,1024,390]) {
      const phone=width===390;
      const suffix=phone?" @phone @phone-only":"";
      async function visit(page: Page) {
        await page.setViewportSize({width,height:phone?844:1000});
        await page.goto(route.path);
        if(width<1280) await page.getByRole("button",{name:"Open navigation"}).click();
        await expect(page.locator('[data-slot="nav-surface"] a[href="/projects/CORE"]')).toBeVisible();
      }
      test(`${route.name} keeps sizes and type at ${width}${suffix}`,async({page,scene})=>{
        expect(scene.projects.length).toBeGreaterThan(0);
        await visit(page);
        await expectDesignAudits(page,route.focusRoots.join(","),route.name);
      });
      if(width===1024) continue;
      test(`${route.name} shows keyboard focus under forced colours at ${width}${suffix}`,async({page,scene})=>{
        expect(scene.projects.length).toBeGreaterThan(0);
        await visit(page);
        await walkFocus(page,route);
      });
    }
  }
}
