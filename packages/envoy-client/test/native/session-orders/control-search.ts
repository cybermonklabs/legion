import { faultsOfOrder } from "./control-orders";
import { searchOrders } from "./search";
import { STARTS } from "./starts";
import { boundaryFaults } from "./boundaries";

const [depth, start = "", order] = process.argv.slice(2);

function found(): readonly (readonly [fault: string, order: string])[] {
  const boundary = boundaryFaults(start);
  if (boundary !== undefined) return boundary.map((fault) => [fault, "one finite input table"]);
  if (order !== undefined) return faultsOfOrder(start, order).map((fault) => [fault, order]);
  const name = STARTS.find((name) => name === start);
  if (name === undefined) throw new Error(`no start is ${start}`);
  return [...searchOrders(name, Number(depth)).found];
}

console.log(JSON.stringify(found().map(([fault, order]) => ({ fault, order }))));
