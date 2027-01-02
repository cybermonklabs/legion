# mutate.py <tree> <search|closed|races>: put one check's faults into the web app's source
import subprocess,sys
root,which=sys.argv[1:3]; src=root+"/packages/dispatch/web/src/"
subprocess.run(["git","-C",root,"checkout","--","."],check=True)
def swap(path,old,new):
    s=open(src+path).read(); assert s.count(old)==1,(path,old,s.count(old)); open(src+path,"w").write(s.replace(old,new))
P="features/agents/AgentMessageComposer.tsx"
if which=="search":
    swap(P,'...(text === "" ? {} : { q: text })','...{}')
    swap(P,"open && !waits && list.hasNextPage && (atEnd || (shown < ISSUE_ROWS && !list.isError));","open && !waits && list.hasNextPage && atEnd;")
elif which=="closed":
    swap(P,'const closed = chosen.data === null || chosen.data?.status === "done";','const closed = issueKey !== "" && list.data !== undefined && !rows.has(issueKey);')
elif which=="races":
    swap("api/issue-pages.ts","    if (rows.size === counted) return inOrder();","    return inOrder();")
    swap("features/project/board-cache.ts","const doubted = foundNone && !listed;","const doubted = false && foundNone && !listed;")
else: sys.exit("unknown control "+which)
print(subprocess.run(["git","-C",root,"diff","--stat"],capture_output=True,text=True).stdout)
