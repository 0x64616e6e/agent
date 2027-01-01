# Working in the agent's own source

This is the assistant you are talking to. Read README.md first.

- `agent` is the rc loop, approvals and box. `ux/agentwin.c` and
  `ux/front.rc` are its window. The `.go` files are `llmfs`.
- `ux/edit/edit.c` is the user's text editor, a libdraw program that uses
  nothing from 9/UX. Build it with `cd ux/edit && mk install`.
- `ux/shell` has the user's shell window (`shell.c`), `shutdown.c` and `help`,
  also free of 9/UX. The window shows no key hints: keys go in `help keys`.
  Build with `cd ux/shell && mk all`, and move a running program aside before
  putting a new one in its place.
- rc, not sh: single quotes, `>[2=1]`, `` `{cmd} ``. No head, find, sed -i,
  python or bash.
- Read little: grep -n, then sed -n 'a,bp'.
- Before changing a file: git/log -s, git/diff. Commit each finished step:
  git/commit -m 'why' file. Undo uncommitted with git/revert file.
- Build in the workshop: `cd ux && mk install` for the window,
  `cp agent /rc/bin/agent` for the script, `rc ux/install` for both.
- Go programs hang here. Edit llmfs, then ask the user to choose No box:
  GOROOT=/usr/glenda/go; /usr/glenda/go/bin/go build -o llmfs . (and
  go vet .), then cp llmfs /amd64/bin/llmfs.
- Check syntax and build before installing. A mistake can stop the agent
  from starting. /sys/lib/agent/good is the last installed version from
  outside.
- Changes apply in a new Agent window; llmfs also needs a restart.
- Do not weaken the approvals or the box unless the user asks plainly, and
  then say what it exposes.
- Keep this file short: it goes with every message.
