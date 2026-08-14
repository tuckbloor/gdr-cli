package main

import (
	"fmt"
	"os"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printHelp()
		return nil
	}

	switch args[0] {
	case "init":
		return cmdInit(args[1:])
	case "add":
		return cmdAdd(args[1:])
	case "status":
		return cmdStatus(args[1:])
	case "commit":
		return cmdCommit(args[1:])
	case "log":
		return cmdLog(args[1:])
	case "reflog":
		return cmdReflog(args[1:])
	case "diff":
		return cmdDiff(args[1:])
	case "branch":
		return cmdBranch(args[1:])
	case "checkout", "switch":
		return cmdCheckout(args[1:])
	case "restore":
		return cmdRestore(args[1:])
	case "revert":
		return cmdRevert(args[1:])
	case "reset":
		return cmdReset(args[1:])
	case "merge":
		return cmdMerge(args[1:])
	case "tag":
		return cmdTag(args[1:])
	case "config":
		return cmdConfig(args[1:])
	case "remote":
		return cmdRemote(args[1:])
	case "login":
		return cmdLogin(args[1:])
	case "repo":
		return cmdRepo(args[1:])
	case "push":
		return cmdPush(args[1:])
	case "pull":
		return cmdPull(args[1:])
	case "clone":
		return cmdClone(args[1:])
	case "flow":
		return cmdFlow(args[1:])
	case "version", "--version", "-v":
		fmt.Println("GDR CLI 0.2.1")
		return nil
	case "help", "--help", "-h":
		printHelp()
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printHelp() {
	fmt.Print(`GDR - Global Data Repository

Usage:
  gdr init
  gdr add <path|.>
  gdr status
  gdr commit -m "message"
  gdr log
  gdr reflog [branch]
  gdr diff [--staged|<ref>|<ref> <ref>]
  gdr branch [name|-d name]
  gdr checkout <branch|tag|commit>
  gdr restore <branch|tag|commit|HEAD> -- <path|.> [path...]
  gdr revert <commit>
  gdr reset [--soft|--mixed|--hard] [<branch|tag|commit|HEAD>]
  gdr merge <branch>
  gdr merge --continue
  gdr merge --abort
  gdr merge --ours <path>
  gdr merge --theirs <path>
  gdr tag [name]
  gdr config user.name "Name"
  gdr config user.email "email@example.com"
  gdr login <server> <token>
  gdr remote add origin <owner/repo> [server]
  gdr repo create <name> [--public|--private]
  gdr repo list
  gdr push [--force|-f] [branch]
  gdr pull [branch]
  gdr clone <owner/repo> [directory]
  gdr flow init
  gdr flow feature start <name>
  gdr flow feature finish <name>
  gdr flow release start <version>
  gdr flow release finish <version>
  gdr flow hotfix start <name>
  gdr flow hotfix finish <name>
  gdr flow status
`)
}
