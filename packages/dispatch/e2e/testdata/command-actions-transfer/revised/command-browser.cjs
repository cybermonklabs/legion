const { chromium, expect } = require('@playwright/test');
const assert = require('node:assert/strict');
const input = require('node:readline').createInterface({input:process.stdin})[Symbol.asyncIterator]();
async function signal(action,id='') {
 console.log(JSON.stringify({action,id}));
 const message=await input.next();
 assert.equal(message.value,'true');
 console.error('PROOF',action,id);
}
(async()=>{
 const cfg=JSON.parse((await input.next()).value);
 const browser=await chromium.launch({headless:true});
 console.error('CHROMIUM',browser.version());
 const ctx=await browser.newContext({viewport:{width:1440,height:960}});
 const page=await ctx.newPage();
 const cdp=await ctx.newCDPSession(page);await cdp.send('Network.enable');
 cdp.on('Network.eventSourceMessageReceived',({eventName})=>console.error('SSE',eventName));
 page.setDefaultTimeout(32000);
 page.on('pageerror',err=>console.error('PAGE ERROR',err.message));
 page.on('console',msg=>{if(msg.type()==='error')console.error('CONSOLE',msg.text().slice(0,220));});
 page.on('response',async res=>{const p=new URL(res.url()).pathname; if(p.includes('/going-')||p.includes('whoami')||res.status()>=400) console.error('HTTP',res.request().method(),p,res.status(),res.status()>=400?(await res.text().catch(()=>'' )).slice(0,190):'');});
 const path='/api/v2/going-runs';
 const panel=page.getByRole('complementary',{name:'Command conversation'});
 const button=name=>panel.getByRole('button',{name,exact:true});
 const eventFor=(tail,method)=>page.waitForResponse(r=>new URL(r.url()).pathname===path+tail&&r.request().method()===method);
 async function start(click){const res=eventFor('','POST');await click();const reply=await res;assert.equal(reply.status(),201);return (await reply.json()).id;}
 async function submit(words,action){await panel.getByLabel('Follow up').fill(words);return start(()=>button(action).click());}
 async function act(id,label,route){const req=eventFor('/'+id+'/'+route,'PUT');await button(label).click();const r=await req;assert.equal(r.status(),200);return r.json();}
 const verify=async (id,field)=>{const response=await page.request.get(cfg.url+path+'/'+id);assert.equal(response.status(),200);assert.equal((await response.json()).state,field);};
 try {
  const anon=await ctx.request.get(cfg.url+path);assert.equal(anon.status(),401);console.error('CONTROL anonymous history denied',anon.status());
  await ctx.addCookies([{url:cfg.url,name:cfg.name,value:cfg.cookie,httpOnly:true,sameSite:'Lax'}]);
  const who=await ctx.request.get(cfg.url+'/auth/whoami');assert.equal(who.status(),200);assert.equal((await who.json()).login,cfg.login);
  await ctx.addInitScript(login=>localStorage.setItem('dispatch.search.answer-card:'+login,'on'),cfg.login);
  await page.goto(cfg.url+'/issues/'+cfg.issue);
  await page.getByText('Harbour access plan',{exact:true}).first().waitFor({state:'visible'});
  await signal('signed');
  await page.keyboard.press('Control+k');
  const query=page.getByPlaceholder('Search Dispatch');
  await query.fill('What is the title of '+cfg.issue+'?');
  await page.getByRole('button',{name:'Propose changes',exact:true}).waitFor();
  const first=await start(()=>query.press('Enter'));
  await panel.getByText('The title is Harbour access plan.',{exact:true}).waitFor();await button('Ask').waitFor();await verify(first,'done');await signal('answer',first);
  const follow=await submit('What is this issue about?','Ask');
  await panel.getByText('The issue is about harbour access.',{exact:true}).waitFor();await button('Ask').waitFor();await verify(follow,'done');await signal('follow',follow);
  for(const reject of [true,false]){
   const id=await submit('Assign '+cfg.issue+' to me.','Propose changes');
   await button('Approve selected').waitFor();await verify(id,'waiting');await signal(reject?'beforeReject':'review',id);
   if(reject){await act(id,'Reject','plan-review');await button('Ask').waitFor();await signal('rejected',id);continue;}
   await act(id,'Approve selected','plan-review');await button('Undo').waitFor();await verify(id,'done');await signal('applied',id);
   const receipt=await act(id,'Undo','reversal');assert.equal(receipt.lines[0].fields[0].ok,true);await panel.getByText('assignee: reversed').waitFor();await signal('undone',id);
  }
  await signal('split');
  const split=await submit(`Split ${cfg.issue} into two child issues titled "Server" and "Web" and move all its sub-issues under the appropriate new issue.`,'Propose changes');
  await button('Approve selected').waitFor();assert.equal(await panel.getByRole('checkbox').count(),4);await signal('splitReview',split);
  await act(split,'Approve selected','plan-review');await button('Undo').waitFor();await verify(split,'done');await signal('splitApplied',split);
  const splitUndo=await act(split,'Undo','reversal');assert.equal(splitUndo.lines.length,4);await signal('splitUndo',split);
  await page.getByRole('tab',{name:'Spec',exact:true}).click();
  await page.getByRole('tabpanel',{name:'Spec',exact:true}).getByText('North gate opens at eight.',{exact:true}).waitFor();
  await signal('suggest');
  const suggest=await submit(cfg.suggest,'Propose changes');await button('Approve selected').waitFor();
  assert.equal(await panel.getByRole('checkbox').count(),2);
  await panel.getByText('Please review the proposed ferry schedule.').last().waitFor();
  const old=(await (await page.request.get(cfg.url+path+'/'+suggest+'/plan')).json());
  const diff=panel.locator('details').filter({hasText:'Show changes'});
  await expect(diff).not.toHaveAttribute('open','');
  await diff.locator('summary').click();
  await expect(diff).toContainText('+Board at pier three.');
  await signal('suggestReview',suggest);
  await button('Revise draft').click();
  const revision=panel.getByRole('textbox',{name:'Proposed replacement'});
  const original=await revision.inputValue();
  assert.ok(original.includes('Board at pier three.'),original);
  await revision.fill(original.replace('Board at pier three.','Board at pier four.'));
  await expect(button('Approve selected')).toBeDisabled();
  const changedDraft=eventFor('/'+suggest+'/plan-revisions','POST');
  await button('Save revised draft').click();
  const revised=await changedDraft;
  assert.equal(revised.status(),201,await revised.text());
  assert.notEqual((await revised.json()).version,old.version);
  await expect(button('Revise draft')).toBeVisible();
  await expect(diff).not.toHaveAttribute('open','');
  await diff.locator('summary').click();
  await expect(diff).toContainText('+Board at pier four.');
  await expect(diff).not.toContainText('+Board at pier three.');
  const stale=await page.request.put(cfg.url+path+'/'+suggest+'/plan-review',{
   headers:{Origin:cfg.url,'Idempotency-Key':require('node:crypto').randomUUID()},
   data:{plan:old.plan,version:old.version,decision:'approve',rows:[{row:0,tick:true},{row:1,tick:true}]},
  });
  assert.equal(stale.status(),409,await stale.text());
  await signal('suggestRevised',suggest);
  await panel.getByRole('checkbox').nth(1).uncheck();
  await act(suggest,'Approve selected','plan-review');await button('Undo').waitFor();await verify(suggest,'done');await signal('suggestApplied',suggest);
  const suggested=await act(suggest,'Undo','reversal');assert.equal(suggested.lines.length,1);await signal('suggestUndo',suggest);
  await signal('direct');
  const edit=await submit(cfg.direct,'Propose changes');await panel.getByText('Show changes').click();await panel.getByText(/See the current ferry map/).last().waitFor();await signal('beforeEdit',edit);
  await act(edit,'Approve selected','plan-review');await button('Ask').waitFor();await verify(edit,'done');await signal('edited',edit);
  if(await button('Undo').isVisible()) {
   const res=await act(edit,'Undo','reversal');assert.equal(res.lines[0].fields[0].ok,true);await panel.getByText('document: reversed').waitFor();await signal('restored',edit);
   const again=await submit(cfg.direct,'Propose changes');await button('Approve selected').waitFor();
   await act(again,'Approve selected','plan-review');await button('Undo').waitFor();await verify(again,'done');await signal('secondEdit',again);
   const bob=await browser.newContext();await bob.addCookies([{url:cfg.url,name:cfg.name,value:cfg.bobCookie,httpOnly:true,sameSite:'Lax'}]);
   const iden=await bob.request.get(cfg.url+'/auth/whoami');assert.equal((await iden.json()).login,cfg.bob);
   const changed=await bob.request.post(cfg.url+'/api/v2/artifacts/'+cfg.artifact+'/edits',{headers:{Origin:cfg.url,'Idempotency-Key':require('node:crypto').randomUUID()},data:{ops:[{op:'replace',find:'Harbour access.',with:'Updated harbour access.'}],summary:'Independent update'}});
   assert.equal(changed.status(),200,await changed.text());await bob.close();await signal('other',again);
   const kept=await act(again,'Undo','reversal');const field=kept.lines[0].fields[0];assert.equal(field.ok,false);assert.equal(field.by.id,cfg.bob);
   await panel.getByText(/document: kept/).filter({hasText:cfg.bob}).waitFor();await signal('conflict',again);
  } else console.error('DIRECT_EDIT_UNDO_NOT_OFFERED');
  await signal('pending');
  const pending=await submit('Assign '+cfg.issue+' to me.','Propose changes');await button('Approve selected').waitFor();await verify(pending,'waiting');
  const history=await page.request.get(cfg.url+path);const entries=await history.json();assert.equal(history.status(),200);assert.ok(entries.items.some(e=>e.id===first));assert.ok(entries.items.some(e=>e.id===pending));
  await signal('revoke',first);
  const refusal=eventFor('/'+pending+'/plan-review','PUT');await button('Approve selected').click();const refused=await refusal;
  assert.equal(refused.status(),404);await signal('pendingRefused',pending);
  const fresh=await page.request.get(cfg.url+path);const filtered=await fresh.json();assert.equal(fresh.status(),200);
  assert.equal(filtered.total,0);assert.deepEqual(filtered.items,[]);console.error('HISTORY visible before',entries.total,'after',filtered.total);
  await expect(panel.getByLabel('History').locator('option')).toHaveCount(1);
  assert.equal(await panel.getByLabel('History').innerText(),'History');
  const replay=await page.request.get(cfg.url+path+'/'+first);assert.equal(replay.status(),404);
  console.error('CACHE no withdrawn options; direct status refused',replay.status());
  await panel.getByRole('alert').first().waitFor();assert.equal(await panel.getByText('The title is Harbour access plan.').count(),0);
  const events=await page.request.get(cfg.url+path+'/'+first+'/events');assert.equal(events.status(),200);const frames=await events.text();assert.equal((frames.match(/event: /g)||[]).length,1);assert.match(frames,/event: end/);assert.ok(!frames.includes('Harbour access plan'));assert.match(frames,/"state":"failed"/);assert.doesNotMatch(frames,/done|working|queued/);console.error('REDACTED',frames.trim());await signal('refused',first);
  await signal('signout');const expired=await page.request.get(cfg.url+path);assert.equal(expired.status(),401);assert.ok(!(await expired.text()).includes(first));console.error('HISTORY signed out',expired.status());await signal('cookieRefused');
 }catch(e){console.error('BROWSER BODY',(await page.locator('body').innerText().catch(()=>'' )).slice(-1800));const hist=await ctx.request.get(cfg.url+path);if(hist.ok())console.error('STORED HISTORY',await hist.text());throw e;}
 finally{await browser.close()}
})().then(()=>process.exit(0)).catch(err=>{console.error(err);process.exit(1)});
