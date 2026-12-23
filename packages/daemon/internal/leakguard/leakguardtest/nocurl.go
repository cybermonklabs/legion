package leakguardtest

const NoCurl = "/nonexistent/legion-test-names-no-curl"

const NoGitHub = "file:///nonexistent/legion-test-names-no-github"

const NoNetworkLinked = "-X main.leakguardCurl=" + NoCurl + " -X main.leakguardLsRemoteOrigin=" + NoGitHub
