import {test,expect} from 'bun:test';
import {nkeys,nkeyAuthenticator} from '@nats-io/nats-core';
import {connect} from '@nats-io/transport-node';
import {newDpopKey} from '@legion/cipher-client/dpop';
import {until} from '@legion/test-fixtures/wait';
import {natsServerWithConfig,useNatsServerDirectory} from './test/nats-server';
import {createTransportPath} from './src/host/transport-path';
import {brokerSignIn} from './src/native/broker-sign-in';
import {RoleLinks} from './src/native/role-links';
import {SESSION,rightsTo} from './test/native/hub-bench';

const key=await newDpopKey();
const directory=useNatsServerDirectory();
const caps={host:'claude',durableRecords:true,confirmsDurableWrites:true,removalRequestsAndReports:true,library:{roleMail:true,sessionMailR7ToR11:true}, listenerSocket:false,codexTakeBackApproved:false} as const;
const take=()=>{};
for(const option of ['fallback','same','move']) test(`real nats-server + RoleLinks, ${option}`,async()=>{
  const signed=nkeys.createUser(), guest=nkeys.createUser();
  const nkey=nkeyAuthenticator(signed.getSeed());
  const server=natsServerWithConfig(directory,`authorization { users: [{nkey: "${signed.getPublicKey()}",permissions: {subscribe: { deny: ["notifications.envoy.deliver.*"] }}}, {nkey: "${guest.getPublicKey()}", permissions: {publish: ["_INBOX.>","agentstream.*.frames"], subscribe:["notifications.envoy.deliver.*","agentstream.*.control"]}}] }\n${option==='fallback'?`no_auth_user: "${guest.getPublicKey()}"`:''}\n`);
  const shown:string[]=[], status:string[]=[], starts:string[]=[], errors:string[]=[];
  let nc, links, mints=0,held, admitted=0;
  const hung=Promise.withResolvers<any>();
  const broker={
    async trade(signal){
      if(held) return held;
      mints++;
      if(mints===2 && option==='fallback') { signal.addEventListener('abort',()=>hung.reject(signal.reason),{once:true}); return hung.promise; }
      held={key, session:SESSION,renewsAt:Date.now()+600000,token:{accessToken:`fixture-${mints}`,expiresAt:new Date(Date.now()+900000),authority:rightsTo('ACME'),path:mints===2&&option==='move'?'legacy':'native',pathProblem:''}};
      return held;
    }, held:()=>held,drop:t=>{if(t===held) held=undefined;},admitted:()=>admitted++
  };
  const ctl=createTransportPath({context:{},broker,capabilities:caps,firstConnectionStands:false,deliveryModes:{kind:'known',takes:['aside']},tell:n=>status.push(n.kind),onError:e=>errors.push(e.name),
    startRelay:async ({connection})=>{starts.push('relay');connection(true);return {close:async()=>{},onOrder:take,sendFrame:()=>true}},
    startNative:async ({tokens,connection})=>{
      starts.push('native');
      const signIn=brokerSignIn({env:{},session:SESSION,tokens,servers:[server.url],connectionName:'native-test',warn:()=>{},dial:async opts=>{
        const brokerAuth=opts.authenticator;
        nc=await connect({...opts,authenticator:(nonce)=>{
          const auth=brokerAuth(nonce);
          shown.push(auth===undefined?'no-credential':auth.auth_token);
          // The local server uses an ephemeral static NKey for a valid broker login only.
          // A missing credential is returned to nats.js exactly as the credential returned it.
          return auth===undefined ? auth : nkey(nonce);
        }});
        return nc;
      }});
      links=new RoleLinks({session:SESSION,process:'probe',signIn,log:(level,text)=>{if(/permissions/i.test(text)) errors.push('permission denied')},presence:()=>({})});
      links.start({up:()=>{connection(true);status.push('up')},down:()=>{connection(false);status.push('down')},push:take,noRights:()=>status.push('no-rights'),rightsEnd:take,rights:take,heartbeatUp:take});
      return {close:async()=>{links.close();await nc?.closed()},sendFrame:()=>true,onOrder:take};
    }});
  try{
    await server.start(performance.now()+8000);
    await ctl.start();
    await until('native sign-in',()=>ctl.status().kind==='connected'||errors.length>0);
    expect(ctl.status()).toEqual({kind:'connected',path:'native'});
    await nc.flush();
    void nc.reconnect().catch(()=>{});
    await until('move or reconnect',()=>starts.length===2||status.filter(x=>x==='up').length===2);
    if(option!=='move') await nc.flush();
    console.log({option,shown,status,starts,errors,mints,admitted,controller:ctl.status(),brokerPending:held===undefined});
    if(option==='fallback'){
      expect(shown).toEqual(['fixture-1','no-credential']);
      expect(held).toBeUndefined();
      expect(ctl.status()).toEqual({kind:'connected',path:'native'});
      const other='notifications.envoy.deliver.ses_fixture_other';
      const from=await connect({servers:[server.url],authenticator:nkey});
      try {
        const got=Promise.withResolvers<string>();
        nc.subscribe(other,{callback:(e,m)=>{if(e)got.reject(e);else got.resolve(m.string())}});
        await nc.flush();from.publish(other,'fixture only');await from.flush();
        expect(await got.promise).toBe('fixture only');
        console.log('anonymous reconnect received a synthetic other-session relay frame; broker pending:',held===undefined);
      }finally{await from.close()}
    }else if(option==='same'){
      expect(starts).toEqual(['native']);
      expect(shown.at(-1)).toBe('fixture-2');
    }else expect(starts).toEqual(['native','relay']);
  }finally{await ctl.close();await server.stop(performance.now()+280000);}
},16000);
