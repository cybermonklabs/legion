import { ListLibrary } from "../planted/list-order-library";
const plant = process.env.PLANT ?? "";
(globalThis as any).plant = plant;
if (plant.startsWith("the word")) {
  const proto = ListLibrary.prototype as any;
  const gone = new WeakMap<object, Set<string>>();
  const of = (one: object) => { if (!gone.has(one)) gone.set(one, new Set()); return gone.get(one)!; };
  const cut = (one: any, call: any) => {
    if (call === undefined || call.saved.length === 0) return call;
    const saved = plant === "the word saved never goes" ? [] : call.saved.filter((topic: string) => !of(one).has(topic));
    if (saved.length === call.saved.length) return call;
    if (saved.length + call.add.length + call.remove.length === 0 && !call.start && !call.whole) return undefined;
    return { ...call, saved };
  };
  const { offers, sends, answer } = proto;
  proto.offers = function (isAgain: boolean) { return cut(this, offers.call(this, isAgain)); };
  proto.sends = function (isAgain: boolean) { return cut(this, sends.call(this, isAgain)); };
  proto.answer = function (call: any, said: any, saving: any) {
    const named = [...(said.list?.taken_off.values() ?? [])].flat();
    if (said.status === "changed") for (const topic of call.saved) if (named.includes(topic)) of(this).add(topic);
    return answer.call(this, call, said, saving);
  };
}
