## ree-mmtr-downgrader
Downgrade RE Engine master materials from version 5 to version 4

### Setup
Copy `dxcompiler.dll` and `dxil.dll` (DirectXShaderCompiler v1.10.2611, `bin\x64`) next to the exe, or pass `-dxc <folder>`.

### Usage
```
mmtrdown [flags] <file or folder>...

# Convert every material in a mod, taking references from the game's PAKs
mmtrdown -paks "D:\Games\Monster Hunter Wilds" -o v4 "D:\Games\Monster Hunter Wilds\natives"

# Show which reference each file would use, without converting
mmtrdown -n -paks "D:\Games\Monster Hunter Wilds" path\to\natives

# Loose files that are not under a natives folder need a path list to be found
mmtrdown -paks "D:\Games\Monster Hunter Wilds" -list MHWs_STM_Release.list path\to\files
```

| Flag | Meaning |
| --- | --- |
| `-paks` | Game folder or `.pak` file. Repeatable. |
| `-r` | Also search subfolders of `-paks` folders. |
| `-list` | Path list, for files not under a `natives` folder. |
| `-save-refs` | Copy the v4 references found in PAKs to a folder. |
| `-ref` | One v4 original for every file; `-paks` is then ignored. |
| `-o` | Output folder, default `v4`. |
| `-inplace` | Replace the inputs, keeping `.v5.bak` copies. |
| `-n` | Dry run. |
| `-dxc` | Folder with the two DLLs. |

References are tried in this order: the same path in the PAKs, other paths in `-list` with the same file name, a numbered neighbor (`mas990010_0` for `mas990010_4`), then none. A reference is only a check: the layout is read from the file being converted. Only v4 copies are used.

### Bindless textures
v5 shaders check a per material marker before using bindless textures. The v4 game does not write it, so the check is removed.

### License
See [LICENSE](./LICENSE) file.
