import {test,expect,afterEach,jest} from 'bun:test';
import {turn} from '@legion/test-fixtures/fake-clock';
import {createTransportPath} from './src/host/transport-path';
import {rightsTo,SESSION} from './test/native/hub-bench';
const caps={host:'claude',durableRecords:true,confirmsDurableWrites:true,removalRequestsAndReports:true,library:{roleMail:true,sessionMailR7ToR11:true},listenerSocket:false,codexTakeBackApproved:false} as const;
const pending={kind:'pending'};const known={kind:'known',takes:['aside']};const latest={kind:'known',takes:['steer']};
const snapshot=(id,path='native',pathProblem='')=>({session:SESSION,token:{accessToken:`fixture-${id}`,path,pathProblem,authority:rightsTo('ACME'),expiresAt:new Date(Date.now()+900000)}});
const closes=[];afterEach(async()=>{for(const ctl of closes.splice(0))await ctl.close();jest.useRealTimers()});
async function pass(ms){for(let t=0;t<ms;t+=1000){jest.advanceTimersByTime(1000);await turn()}}
function rig(initial='legacy', deliveryModes=pending){
  const requests=[],events=[],inputs=[],notices=[],errors=[],answers=[];let held=snapshot(1,initial);
  const knobs={closeGate:null,openGate:null,nFails:0,orderRefused:false,relayRefused:false,tradeOnOpen:false,hangOnOpen:false};let parallel=0,peak=0;
  const trade=async signal=>{if(held)return held;requests.push(signal);const next=await answers.shift();if(!next)throw new Error('broker unavailable');return held=next};
  const broker={trade,held:()=>held,drop:t=>{if(t===held)held=undefined},admitted:()=>events.push('admit')};
  const factory=async (input,path)=>{
    inputs.push(input);events.push('start '+path);if(knobs.relayRefused&&path==='relay')throw new Error('relay refused');
    parallel++;peak=Math.max(peak,parallel);
    if(knobs.tradeOnOpen){void input.tokens.trade().then(()=>events.push('trade ok'),()=>events.push('trade ended'))}
    if(knobs.openGate)await knobs.openGate.promise;
    input.connection(true);return {
      onOrder:()=>{if(knobs.orderRefused)throw new Error('order refused')},sendFrame:()=>true,
      close:async()=>{events.push('close '+path);const gate=knobs.closeGate;knobs.closeGate=null;await gate?.promise;if(knobs.nFails>0){knobs.nFails--;throw new Error('close refused')}parallel--;events.push('closed '+path)}
    }
  };
  const ctl=createTransportPath({capabilities:caps,context:{},deliveryModes,firstConnectionStands:false,broker,startNative:i=>factory(i,'native'),startRelay:i=>factory(i,'relay'),tell:n=>notices.push(n),onError:e=>errors.push(e.message),random:()=>0});closes.push(ctl);
  const give=async (answer)=>{held=undefined;answers.push(answer);void inputs.at(-1).tokens.trade().catch(()=>{});await turn()};
  return {knobs,ctl,give,requests,events,inputs,notices,errors,answers,get peak(){return peak},get live(){return parallel}};
}
for (const when of ['old close','new start','retry close','session close']) test('broker reply and changed modes during '+when,async()=>{
  jest.useFakeTimers();const h=rig();await h.ctl.start();await h.give(snapshot(2));const ask=Promise.withResolvers();h.answers.push(ask.promise);await pass(30000);expect(h.requests.length).toBe(2);
  const gate=Promise.withResolvers();if(when==='new start')h.knobs.openGate=gate;else if(when==='retry close')h.knobs.nFails=1;else h.knobs.closeGate=gate;
  const set=h.ctl.setDeliveryModes(known);await turn();
  if(when==='retry close'){expect(h.ctl.status().kind).toBe('close-failed');h.knobs.closeGate=gate;await pass(2000);expect(h.ctl.status().kind).toBe('switching')}
  const finish=when==='session close'?h.ctl.close():null;await h.ctl.setDeliveryModes(pending);await h.ctl.setDeliveryModes(latest);ask.resolve(snapshot(3,'legacy'));await turn();gate.resolve();await set;await finish;await turn();
  console.log(when,h.events,h.ctl.status(),h.inputs.at(-1).takes(),'peak',h.peak);
  expect(h.peak).toBe(1);expect(h.notices).toEqual([]);
  if(finish){expect(h.live).toBe(0);expect(h.ctl.status().kind).toBe('closed');expect(h.events.filter(x=>x.startsWith('start'))).toHaveLength(1)}
  else {expect(h.ctl.status()).toEqual({kind:'connected',path:'relay'});expect(h.inputs.at(-1).takes()).toEqual(['steer']);if(when!=='new start')expect(h.events).not.toContain('start native')}
});
test('retry failed closes without waiting for the broker',async()=>{
  jest.useFakeTimers();const h=rig();await h.ctl.start();await h.give(snapshot(2));h.knobs.nFails=3;await h.ctl.setDeliveryModes(known);await pass(14000);expect(h.requests).toHaveLength(1);expect(h.ctl.status()).toEqual({kind:'connected',path:'native'});expect(h.errors).toHaveLength(3);expect(h.peak).toBe(1);
});
test('order setup throws, close fails, later close succeeds',async()=>{
  jest.useFakeTimers();const h=rig('native',known);h.knobs.orderRefused=true;h.knobs.nFails=1;await h.ctl.start();await turn();expect(h.ctl.status().kind).toBe('close-failed');h.knobs.orderRefused=false;await pass(2000);expect(h.peak).toBe(1);expect(h.live).toBe(1);expect(h.errors).toEqual(['order refused','close refused']);
});
test('relay failing to start for three minutes stays silent',async()=>{
  jest.useFakeTimers();const h=rig();h.knobs.relayRefused=true;await h.ctl.start();await pass(180000);expect(h.notices).toHaveLength(0);expect(h.errors.length).toBeGreaterThan(3);
});
test('pending modes hold native for two minutes; one silent and one recovered notice',async()=>{
  jest.useFakeTimers({now:Date.parse('2026-12-29T00:00:00Z')});const h=rig('native');for(let i=0;i<6;i++)h.answers.push(snapshot(i+2));await h.ctl.start();await pass(180000);await h.ctl.setDeliveryModes(known);expect(h.notices.map(n=>n.text)).toEqual(['No messages have reached this session since 2026-12-29T00:00:00Z. It tries again by itself.','Messages arrive again.']);expect(h.requests).toHaveLength(6);
});
test('a new reason while a retry closes the previous path',async()=>{
  jest.useFakeTimers();const h=rig();await h.ctl.start();await h.give(snapshot(2));const ask=Promise.withResolvers();h.answers.push(ask.promise);await pass(30000);h.knobs.nFails=1;await h.ctl.setDeliveryModes(known);const gate=Promise.withResolvers();h.knobs.closeGate=gate;await pass(2000);ask.resolve(snapshot(3,'','try_again'));await turn();gate.resolve();await turn();expect(h.live).toBe(0);expect(h.notices.map(n=>n.text)).toEqual(["No messages arrive now: Envoy's sign-in does not say on which path this session is (try_again). The session asks again by itself."]);expect(h.events).not.toContain('start native');
});
