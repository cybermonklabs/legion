export function sameObjects<T>(left: readonly T[] | null, right: readonly T[] | null): boolean {
  if (left === right) return true;
  if (left === null || right === null || left.length !== right.length) return false;
  return left.every((item, index) => item === right[index]);
}
