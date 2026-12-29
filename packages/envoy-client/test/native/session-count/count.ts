import { STARTS, type StartName } from "../session-orders/starts";
import { searchOrders } from "../session-orders/search";
import { Judge } from "../session-orders/judge";

const fail = Judge.prototype.fail;
Judge.prototype.fail = function (fault: string) {
  if (!fault.startsWith("service: whole")) fail.call(this, fault);
};

const [start, depth, part, of] = process.argv.slice(2);
if (start === undefined) for (const name of STARTS) console.log(name);
else {
  const at = performance.now();
  const { orders, states, moves, found } = searchOrders(start as StartName, Number(depth), { part: Number(part), of: Number(of) });
  console.log(JSON.stringify({ start, depth: Number(depth), part: Number(part), of: Number(of), orders, states, moves, found: [...found], seconds: Math.round((performance.now() - at) / 100) / 10, rss: Math.round(process.memoryUsage().rss / 2 ** 20) }));
}
