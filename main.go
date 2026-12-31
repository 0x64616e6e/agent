// Llmfs serves conversations with a language model as files.
//
//	/mnt/llm/clone     open and read: starts a conversation, gives its number
//	/mnt/llm/models    the models to choose from
//	/mnt/llm/N/ctl     settings; write model, budget, stop, clear or close
//	/mnt/llm/N/system  standing instructions
//	/mnt/llm/N/prompt  write a message; closing the file sends it
//	/mnt/llm/N/reply   the answer, as it arrives
//	/mnt/llm/N/log     the conversation so far
//	/mnt/llm/N/usage   tokens used
//
// conv.go is what a conversation does, fs.go turns that into files, ninep.go
// speaks the protocol, model.go holds the fake models, deepseek.go a real one, and
// web.go looks things up.
package main

import (
	"fmt"
	"os"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "llmfs: %v\n", err)
		os.Exit(1)
	}
}
