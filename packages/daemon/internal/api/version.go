package api

// DaemonAPIVersion is the number of the requests and answers that this daemon serves. Raise it by one when a
// `legion` of an older release can no longer talk to this daemon.
const DaemonAPIVersion = 496

// DaemonAPIFloor is the least number of a pod that this daemon can serve. A pod carries the number of the daemon
// that made it, and an update round replaces a pod below the floor: to raise the floor is to let the daemon replace
// each older pod.
const DaemonAPIFloor = 384
