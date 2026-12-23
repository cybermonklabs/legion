package docs

import "time"

const maxMessageBytes = 64 << 20

const peerWriteQueueBytes = 70 << 20

const syncFrameTargetBytes = 64 << 10

const peerWriteQueueFrames = peerWriteQueueBytes/syncFrameTargetBytes + 1

const slowestReaderBytesASecond = syncFrameTargetBytes * 4

const peerWriteTimeout = peerWriteQueueBytes / slowestReaderBytesASecond * time.Second
