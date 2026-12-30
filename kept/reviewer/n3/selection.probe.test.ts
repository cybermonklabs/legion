import {afterEach,expect,jest,test} from 'bun:test';
import {newDpopKey} from '@legion/cipher-client/dpop';
import {BrokerTokenClient} from '@legion/cipher-client/token-client';
import {SUBJECT_TOKEN_TYPE_KUBERNETES} from '@legion/cipher-client/wire';
import {turn,turnsUntil} from '@legion/test-fixtures/fake-clock';
import {cipherTokenResponse} from '@legion/test-fixtures/cipher-exchange';
import {errors} from '@nats-io/nats-core';
import {tokenFunctionsOf,fakeConnection} from './src/__tests__/nats-keeper-stand-ins';
import {brokerSignIn} from './src/native/broker-sign-in';
import {createTransportPath,tokenPathRequest} from './src/host/transport-path';
import {brokerNatsCredential,keepNatsCredential} from './src/nats-credential';
import {MemoryHub} from './test/native/memory-nats';
import {rightsTo,SESSION} from './test/native/hub-bench';
import {Timeline} from './test/native/role-mail-runs/timeline';
const key=await newDpopKey();
const capabilities={host:'pi',durableRecords:true,confirmsDurableWrites:true,removalRequestsAndReports:true,library:{roleMail:true,sessionMailR7ToR11:true}, listenerSocket:false,codexTakeBackApproved:false} as const;
const known={kind:'known', takes:['aside']};const pending={kind:'pending'};
const token=(id,path='native',problem='',authority=rightsTo('ACME'))=>({key,session:SESSION,renewsAt:Date.now()+300_000,token:{accessToken:`fixture-${id}`,path,pathProblem:problem,authority,expiresAt:new Date(Date.now()+600_000)}});
const nil=()=>{};
const connection=(close=async()=>{})=>({close,sendFrame:()=>true,onOrder:nil});
const received=[];afterEach(async()=>{jest.useRealTimers();for (const clean of received.splice(0).reverse()) await clean()});
async function advance(ms){for(let left=ms;left>0;left-=1000){jest.advanceTimersByTime(Math.min(1000,left));await turn()}}
function rig(extra={}){
  let held=token(1),next=2;
  const inputs=[],events=[],errors=[],notices=[],drops=[];
  const broker={trade:async()=>held??=token(next++),held:()=>held,drop:t=>{drops.push(t.token.accessToken);if(t===held)held=undefined;},admitted:nil};
  const start=async(input,path)=>{events.push('start '+path);inputs.push(input);input.connection(true);return connection(async()=>{events.push('stop '+path)})};
  const ctl=createTransportPath({context:{},capabilities,firstConnectionStands:false,deliveryModes:known,broker,startRelay:x=>start(x,'relay'),startNative:x=>start(x,'native'),onError:e=>errors.push(e.message),tell:n=>notices.push(n),random:()=>0,...extra});
  received.push(()=>ctl.close());
  return {ctl,inputs,events,errors,notices,broker,drops,get held(){return held},set held(t){held=t}};
}
function real(...answers){
  const requests=[];const client=new BrokerTokenClient({brokerUrl:'https://broker.invalid',session:SESSION,key,subject:{read:async()=>({token:'fixture.identity.pod',tokenType:SUBJECT_TOKEN_TYPE_KUBERNETES}),describe:()=> 'test identity'},
    ...tokenPathRequest({capabilities,firstConnectionStands:false,replaced:[{session:'ses_last'}]}),log:nil,
    fetch:async(url,init)=>{requests.push(new URLSearchParams(await new Response(init.body).text()));const extra=await answers[requests.length-1];return cipherTokenResponse(`test-key-${requests.length}`,900,extra)}
  });
  received.push(()=>client.close());const broker={...tokenFunctionsOf(client,SESSION),admitted:()=>client.admitted()};
  return {broker,client,requests};
}
async function sign(input,hook=async()=>{},useClock=false){
  const clock=new Timeline(Date.now(),60),hub=new MemoryHub(clock),shown=[],sockets=[];
  const signIn=brokerSignIn({env:{},session:SESSION,tokens:input.tokens,servers:['nats://unused'],connectionName:'test',warn:nil,...(useClock?{clock}:{}),dial:async options=>{
    const auth=await options.authenticator('nonce');shown.push(auth?.auth_token);await hook(shown.length);const socket=hub.connect();sockets.push(socket);return socket}});
  received.push(async()=>{for(const c of sockets)await c.close()});
  return {signIn,shown,clock};
}
test('broker reason with a closing parenthesis, newline and a second agent instruction',async()=>{
  const reason='try_again).\nInjected test line (outside';
  const r=real({envoy_path_problem:reason,other:'not rendered',credential_id:'not rendered'});
  const h=rig({broker:r.broker});await h.ctl.start();
  console.log('notice',h.notices[0],'request',r.requests[0].get('envoy_paths'),r.requests[0].get('envoy_replaces'));
  expect(r.requests[0].get('envoy_paths')).toBe('legacy native');expect(r.requests[0].get('envoy_replaces')).toBe('ses_last');
  expect(h.notices[0].text.split('\n')).toHaveLength(2);
  expect(h.notices[0].text).not.toContain('not rendered');
});
test('a valid sign-in authority is not necessarily valid role authority',async()=>{
  const r=real({envoy_path:'native',authority:{...rightsTo('ACME'),scope:'future_scope'}});
  const h=rig({broker:r.broker});await h.ctl.start();const s=await sign(h.inputs[0]);const signed=await s.signIn();
  console.log('authority',r.client.inHand()?.authority?.scope,'signed rights',signed.rights,'status',h.ctl.status(),'notices',h.notices);
  expect(r.client.inHand()?.authority?.scope).toBe('future_scope');expect(signed.rights).toBeUndefined();
});
test('late overlapping admission masks the token that is in the real broker cache',async()=>{
  jest.useFakeTimers();
  const n={envoy_path:'native',authority:rightsTo('ACME')};const r=real({...n,expires_in:8},n,{envoy_path:'legacy'});
  const h=rig({broker:r.broker,startNative:async i=>{h.events.push('start native');h.inputs.push(i);return connection()}});await h.ctl.start();
  const a=Promise.withResolvers<void>();const s=await sign(h.inputs[0],async i=>{if(i===1)await a.promise});
  const first=s.signIn();await turnsUntil('first dial',()=>s.shown.length===1);
  await advance(4100);const second=await s.signIn();h.inputs[0].connection(true);a.resolve();const late=await first;
  await late.connection.close();await second.connection.close();h.inputs[0].connection(false);
  await s.signIn().catch(nil);await turn();
  console.log('race',s.shown,'requests',r.requests.length,'paths',h.events);
  expect(s.shown).toEqual(['test-key-1','test-key-2','test-key-2']);expect(r.requests).toHaveLength(2);
});
test('serial sign-ins with the pooled client fetch a real changed path and stop naming the predecessor',async()=>{
  const r=real({envoy_path:'native',authority:rightsTo('ACME')},{envoy_path:'legacy'});const h=rig({broker:r.broker});await h.ctl.start();
  const s=await sign(h.inputs[0]);const first=await s.signIn();await first.connection.close();h.inputs[0].connection(false);await s.signIn().catch(nil);await turn();
  expect(s.shown).toEqual(['test-key-1']);expect(h.events).toEqual(['start native','stop native','start relay']);expect(r.requests[1].get('envoy_replaces')).toBeNull();
});
test('signed token 2 refused twice, first stays up and pathless renewal withheld',async()=>{
  const h=rig();await h.ctl.start();const i=h.inputs[0];const s=await sign(i,async k=>{if(k>1)throw new errors.AuthorizationError("'Authorization Violation'")},true);
  await s.signIn();h.held=token(2,'native','',rightsTo('BRAVO'));const second=s.signIn().catch(()=>false);await s.clock.runUntil(s.clock.now()+60000);expect(await second).toBe(false);
  expect(h.ctl.sendFrame(new Uint8Array())).toBe(true);h.held=token(3,'');void i.tokens.trade().catch(nil);await turn();expect(h.events).toEqual(['start native']);expect(h.drops).toHaveLength(1);
});
test('keeper renewal immediately before drop and same-credential redial uses unpresented renewal once',async()=>{
  jest.useFakeTimers();const h=rig();h.held={...token(1,'legacy'),renewsAt:Date.now()+1000};await h.ctl.start();const i=h.inputs[0];const c=brokerNatsCredential({},SESSION,undefined,undefined,i.tokens);await c.ready();c.authenticator('1');c.admitted();
  const flush=Promise.withResolvers<void>();const fake=fakeConnection(nil);fake.connection.flush=()=>flush.promise;const stop=keepNatsCredential(fake.connection,c,nil);
  h.held=token(2,'');await advance(1000);expect(c.needsReconnect()).toBe(true);i.connection(false);expect(c.authenticator('2')?.auth_token).toBe('fixture-2');fake.push('reconnect');i.connection(true);await turn();flush.resolve();await turn();
  expect(fake.reconnects).toEqual([]);expect(h.drops).toHaveLength(0);stop();fake.close();
});
test('first trade stays unanswered for three minutes, closes, late reply cannot resurrect it',async()=>{
  jest.useFakeTimers();const gate=Promise.withResolvers<any>();const h=rig();h.broker.trade=()=>gate.promise;const start=h.ctl.start();await advance(180000);
  expect(h.notices.map(x=>x.kind)).toEqual(['silent']);await h.ctl.close();await h.ctl.setDeliveryModes(known);gate.resolve(token(2));await start;expect(h.ctl.status().kind).toBe('closed');expect(h.events.length).toBe(0);expect(h.notices).toHaveLength(1);
});
test('late same-path credential adoption while waiting for modes',async()=>{
  jest.useFakeTimers();const reissued=Promise.withResolvers<any>();const r=real({envoy_path:'legacy',expires_in:600}, {envoy_path:'native',authority:rightsTo('ACME')},reissued.promise,{envoy_path:'legacy'});
  const h=rig({broker:r.broker,deliveryModes:pending,startNative:async input=>{h.events.push('start native');const ns=await sign(input);await ns.signIn(input.signal);input.connection(true);return connection()}});
  await h.ctl.start();const i=h.inputs[0];const c=brokerNatsCredential({},SESSION,undefined,undefined,i.tokens);await c.ready();c.authenticator('first');c.admitted();
  jest.advanceTimersByTime(300000);void c.renew().catch(nil);await turnsUntil('pending native reply',()=>r.client.inHand()?.path==='native');await turn();
  i.connection(false);expect(c.authenticator('down')).toBeUndefined();await turnsUntil('trade begun',()=>r.requests.length===3);
  // The broker keeps trading after the caller's own signal expires. See BrokerTokenClient.#joined.
  await advance(21000);reissued.resolve({envoy_path:'legacy'});await turnsUntil('late relay reply',()=>r.client.inHand()?.path==='legacy');await turn();
  expect(c.authenticator('retry')?.auth_token).toBe('test-key-3');c.admitted();i.connection(true);await h.ctl.setDeliveryModes(known);await turn();
  await turnsUntil('fourth answer',()=>h.events.length===4);
  console.log('late reply',h.events,'held',r.client.inHand()?.path,'controller',h.ctl.status(),'trades',r.requests.length);
  expect(h.events).toEqual(['start relay','stop relay','start native','start relay']);expect(r.requests).toHaveLength(4);
});
