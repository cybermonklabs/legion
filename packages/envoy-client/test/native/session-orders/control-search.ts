import { searchOrders } from "./search";
import type { StartName } from "./starts";

const [depth, start] = process.argv.slice(2);
const found = [...searchOrders(start as StartName, Number(depth)).found].map(([fault, order]) => ({
  fault,
  order,
}));
console.log(JSON.stringify(found));
