#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/envoy-client/src/transport.ts', '          body: `(its body did not arrive: ${errorClass(error)})`,\n          bodyReadFailed: true,\n', '          body: `(its body did not arrive: ${errorClass(error)})`,\n')]

if __name__ == "__main__":
    main(CHANGES)
