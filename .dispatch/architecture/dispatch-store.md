---
title: Postgres store and migrations
parent: dispatch-platform
<<<<<<< base
depends_on: {clock: build, contracts: build, dispatch-auth: build, dispatch-broadcast: runtime, dispatch-duty: build, dispatch-github: build, dispatch-model: runtime, dispatch-platform: build, dispatch-pmdoc: build, dispatch-versions: build, dispatch-text: build, pgmigrate: build, dispatch-lib: build, envoy-listener: build}
||||||| f6f9f244
depends_on: {clock: build, contracts: build, dispatch-auth: build, dispatch-broadcast: runtime, dispatch-duty: build, dispatch-github: build, dispatch-model: runtime, dispatch-platform: build, dispatch-versions: build, pgmigrate: build, dispatch-lib: build, envoy-listener: build}
=======
depends_on: {clock: build, contracts: build, dispatch-auth: build, dispatch-broadcast: runtime, dispatch-duty: build, dispatch-github: build, dispatch-model: build, dispatch-platform: build, dispatch-versions: build, pgmigrate: build, dispatch-lib: build, envoy-listener: build}
>>>>>>> source
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/accessrule, packages/envoy/internal/dispatch/store/dpopreplay, packages/envoy/internal/dispatch/store/peoplestore, packages/envoy/internal/dispatch/store/projectowners, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof, packages/envoy/internal/dispatch/eventidtest, packages/envoy/poolguard, packages/envoy/internal/dispatch/xidwindowtest]
---
