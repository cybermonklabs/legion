#!/usr/bin/env bash
# mkcopy.sh <dir>: a fresh copy of the tree's native code and its harness
P=${MJ_PACKAGE:?the envoy-client package, by its absolute path}
mkdir -p "$1/src" "$1/test"
cp -r $P/src/native "$1/src/"; cp -r $P/test/native "$1/test/"
cp $P/mj-run/mailbox-fix.txt "$1/src/native/mailbox.ts"
ln -sfn $P/node_modules "$1/node_modules"; cp $P/tsconfig.json $P/package.json "$1/"
echo 'export const internals = { drawn };' >> "$1/test/native/mailbox-order-search.ts"
