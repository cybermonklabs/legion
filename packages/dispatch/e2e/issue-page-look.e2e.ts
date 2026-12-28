/** @stack real Check the running app, its shipped font, and the release notices on every route. */
import { ROUTES } from '../web/src/route-data';
import { uploadAgentPicture } from './api';
import { typefaceAddress, typefaceStatuses } from './issue-page-typeface';
import { reviewedRoutes } from './review-routes';
import { seedReviewRoutes } from './review-seed';
import { expect, test } from './test';
import { withAlice } from './users';
import { reviewSessions } from './workspace';

test('shared Inter, monospace and notices on each registered route', async ({browser}) => {
  test.setTimeout(240_000);
  const seed = await seedReviewRoutes({boundMs: 60000});
  const session = reviewSessions[0]?.session_id;
  if (!session) throw new Error("missing seeded review session");
  const slug = await uploadAgentPicture(session, 'shot.png');
  const covered = new Set<string>();
  await withAlice(browser, async page => {
    const matchesFont = async () => page.evaluate(async () => {
      await document.fonts.ready;
      const first = (node: Element) => getComputedStyle(node).fontFamily.split(',')[0].trim().replace(/["']/g,'');
      const root=document.querySelector('main') ?? document.querySelector('#root') ?? document.body;
      const walk=document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const wrong:string[]=[];
      let count=0, monospace=0;
      const monoFields = [
        "code, pre, samp, kbd:not(.font-sans)",
        '[data-testid="issue-identity"] > div:first-child > p',
        'button[aria-label^="Copy session ID "]',
        'button[aria-label^="Copy session title "]',
        'table[aria-label="Projects"] td:first-child:not([colspan])',
        'table[aria-label="Architecture sources"] td:not([colspan]):nth-child(-n+3)',
        'table[aria-label="Legion daemons"] td:not([colspan]):nth-child(-n+2)',
        'table[aria-label="Agent tokens"] td:nth-child(2)',
      ].join(", ");
      for(let text=walk.nextNode(); text; text=walk.nextNode()) {
        const el=text.parentElement;
        if(!el || !text.textContent?.trim() || el.closest('svg,style,script,[hidden]') || !el.checkVisibility({visibilityProperty:true,opacityProperty:true})) continue;
        const range=document.createRange();
        range.selectNodeContents(text);
        if(![...range.getClientRects()].some(b=>b.width>1 && b.height>1)) continue;
        const stack=getComputedStyle(el).fontFamily;
        const mono = el.closest(monoFields) !== null;
        if(mono) monospace++;
        count++;
        const family = first(el);
        if (mono ? !/mono/i.test(family) : family !== "Dispatch Inter") {
          wrong.push(`${el.tagName} ${text.textContent.trim().slice(0,32)}: ${stack}`);
        }
      }
      return {html:first(document.documentElement),body:first(document.body),count,monospace,wrong:wrong.slice(0,6)};
    });
    const notices = await page.request.get('/THIRD_PARTY_NOTICES.txt');
    expect(notices.status()).toBe(200);
    const text=await notices.text();
    const interNotice=(body:string) => /^Inter@4\.1\nLicense: OFL-1\.1$/m.test(body) && body.includes('SIL OPEN FONT LICENSE Version 1.1');
    expect(interNotice(text.replace(/^Inter@4\.1\nLicense: OFL-1\.1$/gm,''))).toBe(false);
    expect(interNotice(text)).toBe(true);
    for (const route of ROUTES) {
      const reviewed=reviewedRoutes.find(r=>route.paths.some(p=>p===r.pattern));
      let url: string | undefined=reviewed?.path(seed) ?? route.paths[0];
      if (!url) throw new Error(`missing path for ${route.id}`);
      if (route.id==='agent-artifact') url=`/agents/${session}/artifacts/${slug}`;
      expect(url,route.id).not.toMatch(/[:*]/);
      const response=await page.goto(url);
      expect(response?.status(),route.id).toBe(200);
      if (reviewed) {
        const ready=reviewed.ready(page);
        expect(ready.length,route.id).toBeGreaterThan(0);
        for (const located of ready) await expect(located,route.id).toBeVisible({timeout:15000});
      } else if ('redirectTo' in route) {
        await expect.poll(()=>new URL(page.url()).pathname,{message:route.id}).toBe('/');
        await expect(page.getByRole('heading',{level:1,name:/^(Inbox|Done|Answered by you)/})).toBeVisible();
      } else if (route.id==='agent-artifact') {
        await expect(page.getByRole('img',{name:'shot.png version 1'})).toBeVisible();
      } else if (route.id==='unsent-edits') {
        await expect(page.getByText('No unsent edits are kept in this browser.')).toBeVisible();
      } else throw new Error(`No live route assertion for ${route.id}`);
      if(covered.size === 0) {
        const wrong=await page.addStyleTag({content:'main h1, main h1 * {font-family: system-ui !important}'});
        const broken=await matchesFont();
        expect(broken.body).toBe('Dispatch Inter');
        expect(broken.wrong.some(line=>line.includes('system-ui')),route.id).toBe(true);
        await wrong.evaluate(node => node.parentNode?.removeChild(node));
        const heading = page.locator("main h1:visible").first();
        const sample = await heading.evaluateHandle(node => {
          const code = document.createElement("code");
          code.textContent = "example.ts";
          code.style.fontFamily = "monospace";
          node.append(code);
          return code;
        });
        try {
          await heading.evaluate(node => node.classList.add("font-mono"));
          try {
            const stack = await heading.evaluate(node => getComputedStyle(node).fontFamily);
            expect(stack.split(",")[0], route.id).toMatch(/mono/i);
            const reading = await matchesFont();
            expect(reading.wrong.some(line => line.includes("example.ts")), route.id).toBe(false);
            expect(
              reading.wrong.some(line => line.endsWith(`: ${stack}`)),
              `${route.id}: missed font-mono class on ordinary heading`,
            ).toBe(true);
          } finally {
            await heading.evaluate(node => node.classList.remove("font-mono"));
          }
          const headingFont = await page.addStyleTag({
            content: "main h1, main h1 * { font-family: monospace !important }",
          });
          try {
            const reading = await matchesFont();
            expect(reading.monospace, route.id).toBeGreaterThan(0);
            expect(reading.wrong.some(line => line.includes("example.ts")), route.id).toBe(false);
            expect(
              reading.wrong.some(line => line.endsWith(": monospace")),
              `${route.id}: missed monospace heading`,
            ).toBe(true);
          } finally {
            await headingFont.evaluate(node => node.parentNode?.removeChild(node));
          }
          await sample.evaluate(node => { node.style.fontFamily = "sans-serif"; });
          expect((await matchesFont()).wrong.some(line => line.includes("example.ts")), route.id).toBe(true);
        } finally {
          await sample.evaluate(node => node.remove());
        }
        const address=await typefaceAddress(page);
        const asset=await page.request.get(address);
        expect(asset.status()).toBe(200);
        expect((await asset.body()).subarray(0,4).toString('ascii')).toBe('wOF2');
      }
      const actual=await matchesFont();
      expect(actual.html,route.id).toBe('Dispatch Inter');
      expect(actual.body,route.id).toBe('Dispatch Inter');
      expect(actual.count,route.id).toBeGreaterThan(0);
      expect(actual.wrong,route.id).toEqual([]);
      await expect.poll(()=>typefaceStatuses(page),{message:route.id}).toContain('loaded');
      console.log('W9_TYPEFACE',route.id,JSON.stringify(actual));
      covered.add(route.id);
    }
  });
  expect(covered.size).toBeGreaterThan(0);
  expect(covered.size).toBe(ROUTES.length);
});
