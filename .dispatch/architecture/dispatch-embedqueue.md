---
title: Meaning search embedding queue
parent: dispatch-server
depends_on: {dispatch-duty: build, dispatch-model: build, dispatch-store: build, dispatch-text: build}
paths: [packages/envoy/internal/dispatch/embedqueue, packages/envoy/internal/dispatch/embed]
---
This component makes the vectors of meaning search and keeps them current. `embed` is the client of the embedder, Cohere Embed v4 on AWS Bedrock or on Azure AI Foundry, and each stored vector records the identity of the embedder that made it. `embedqueue` embeds the rows that the write triggers put in `embeddings`, and it never calls the embedder inside the transaction of a write. Its coverage pass (`Cover`) adds the rows that no trigger wrote and removes the vectors that another embedder made. Its counts loop (`RunCounts`) keeps the counts that the search coverage routes read.
