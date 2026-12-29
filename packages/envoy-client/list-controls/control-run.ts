import {createHash} from "node:crypto";
import {readFileSync,writeFileSync} from "node:fs";
const root=import.meta.dir;
const config=JSON.parse(readFileSync(`${root}/control-config.json`,"utf8"));
const row=config.rows.find((one:{id:string})=>one.id===process.argv[2]);
if(!row)throw new Error(`unknown row ${process.argv[2]}`);
const seed=Number(process.argv[3]??1),count=Number(process.argv[4]??100000),steps=Number(process.argv[5]??120);
for(const file of ["follows","list-answer"]){const hash=createHash("sha256").update(readFileSync(`${root}/${row.head}/src/native/${file}.ts`)).digest("hex");if(hash!==config.hashes[row.head][file])throw new Error("production hash mismatch");console.log("HASH",row.head,file,hash);}
const {EVENTS,ONWARD,WHILE_ASKED,ListOrder}=await import(`${root}/${row.head}/test/native/list-orders.ts`);
const all=(row.alphabet??EVENTS).filter((e:string)=>!row.never.includes(e));
const onward=ONWARD.filter((e:string)=>all.includes(e));
const asked=(WHILE_ASKED??ONWARD).filter((e:string)=>all.includes(e));
const random=(seed:number):(()=>number)=>{let a=seed>>>0;return()=>{a=(a+0x6d2b79f5)|0;let t=Math.imul(a^(a>>>15),1|a);t=(t+Math.imul(t^(t>>>7),61|t))^t;return((t^(t>>>14))>>>0)/4294967296;};};
const qualifies=(order:readonly string[]):boolean=>{let at=0;for(const e of order)if(e===row.story[at])at++;return at===row.story.length;};
const replay=(order:readonly string[]):string[]|undefined=>{const one=new ListOrder();const played=order.filter(e=>one.faults.includes(row.only)?false:one.play(e));if(!one.faults.includes(row.only))one.heals();return one.faults.includes(row.only)&&qualifies(played)?played:undefined;};
let find;
for(let s=seed;s<seed+count&&!find;s++){const pick=random(s),one=new ListOrder(),order:string[]=[];for(let d=0;d<steps*12&&order.length<steps&&!one.faults.includes(row.only);d++){const often=one.isHostAsked&&asked.length?asked:onward;const from=pick()<0.6?often:all;const e=from[Math.floor(pick()*from.length)];if(one.play(e))order.push(e);}let best=replay(order);if(!best)continue;for(let smaller=true;smaller;){smaller=false;for(let a=0;a<best.length&&!smaller;a++)for(let b=a;b<best.length&&!smaller;b++){const next=replay(best.filter((_e,i)=>i!==a&&i!==b));if(next&&next.length<best.length){best=next;smaller=true;}}}find={seed:s,order:best};}
console.log("RESULT",JSON.stringify({row:row.id,seed,count,steps,find}));
if(find){const {ListOrder:Traced}=await import(`${root}/${row.head}/test/native/traced.ts`);const one=new Traced();for(const e of find.order)one.play(e);if(!one.faults.includes(row.only))one.heals();console.log("ALL_FAULTS",one.faults);}
