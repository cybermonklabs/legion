import {
  type Selection,
  SelectionError,
  selectionFrom,
  selectionParameters,
  selectionParams,
} from "../../shared/contract";
import { detailParameter } from "./detail/address";
import type { SurfaceQueryParameter } from "./surface";

export interface Address {
  pathname: string;
  search: string;
  selection: Selection | null;
  queryParameters: URLSearchParams;
  detail: string | null;
  error: string | null;
}

const sharedNames = new Set<string>(selectionParameters.map(({ name }) => name));

export function pageHref(path: string, address: Address, samePage: boolean): string {
  if (address.selection === null) return path;
  if (!samePage) return `${path}?${selectionParams(address.selection)}`;
  const params = new URLSearchParams(address.search);
  params.delete(detailParameter);
  const search = params.toString();
  return search ? `${path}?${search}` : path;
}

export function surfaceParameters(
  search: URLSearchParams,
  fields: readonly SurfaceQueryParameter[]
): URLSearchParams {
  const result = new URLSearchParams();
  for (const { name } of fields) {
    for (const value of search.getAll(name)) result.append(name, value);
  }
  return result;
}

export function readAddress(
  pathname: string,
  search: string,
  fields: readonly SurfaceQueryParameter[] = []
): Address {
  const params = new URLSearchParams(search);
  const detail = params.get(detailParameter);
  params.delete(detailParameter);
  const queryParameters = surfaceParameters(params, fields);
  try {
    for (const { name } of fields) {
      if (sharedNames.has(name) || name === detailParameter)
        throw new SelectionError("Page parameters cannot replace the shared selection.", name);
    }
    return {
      pathname,
      search,
      selection: selectionFrom(params, fields),
      queryParameters,
      detail,
      error: null,
    };
  } catch (error) {
    return {
      pathname,
      search,
      selection: null,
      queryParameters,
      detail,
      error: (error as Error).message,
    };
  }
}

export function replaceParameters(
  search: string,
  keys: readonly string[],
  values: URLSearchParams,
  reset: readonly string[] = []
): URLSearchParams {
  const params = new URLSearchParams(search);
  for (const key of keys) params.delete(key);
  for (const [key, value] of values) {
    if (!keys.includes(key))
      throw new SelectionError("Remove the unsupported query parameter.", key);
    params.append(key, value);
  }
  for (const key of reset) params.delete(key);
  return params;
}
