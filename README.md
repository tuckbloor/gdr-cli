# GDR CLI

Global Data Repository command-line client and local version-control engine.

This project does **not** call Git and does not require Git to be installed.

## Build

```bash
go build -o gdr .
```

Windows:

```powershell
go build -o gdr.exe .
```

## First local repository

```bash
gdr init
gdr config user.name "Your Name"
gdr config user.email "you@example.com"
gdr add .
gdr commit -m "Initial commit"
gdr status
gdr log
```

## Branches

```bash
gdr branch develop
gdr checkout develop
gdr branch feature/example
gdr checkout feature/example
```

## GDR Flow

```bash
gdr flow init
gdr flow feature start reports
# edit files, then add + commit
gdr flow feature finish reports

gdr flow release start 1.0.0
# release changes, add + commit
gdr flow release finish 1.0.0

gdr flow hotfix start urgent-fix
# fix, add + commit
gdr flow hotfix finish urgent-fix
```

## Server connection

Create an API token in the GDR Laravel web app, then:

```bash
gdr login http://127.0.0.1:8000 YOUR_TOKEN
gdr repo create my-project --private
gdr push
```

Clone:

```bash
gdr clone username/my-project
```

The local metadata directory is `.gdr/`.
