# fridock

A small auto-hiding dock for X11, written in Go. It talks to the X server
directly, so the binary is static and needs no GTK, Cairo or other system
libraries.

- Launcher and window list in one: an open app highlights its own icon.
  Apps that are not in the dock get a temporary icon.
- Auto-hide, transparency, custom icons, tooltips.
- Clock, battery and keyboard layout widgets.
- Uses about 10 MB of memory, and has no timers running while hidden.

## Build

Needs Go 1.27.5 or newer.

    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o fridock .

## Run

    mkdir -p ~/.config/fridock
    cp config.example ~/.config/fridock/config
    ./fridock

Transparency needs a compositor, such as `xcompmgr` or `picom`. The window
manager must support EWMH; the dock is tested with Openbox.

After editing the config, reload it with `pkill -HUP -x fridock`.

## Mouse

| Action | Result |
|---|---|
| Left click | Start the app, focus it, switch to its next window, or minimize its only window |
| Middle click | Start another instance |
| Right click | Menu |
| Wheel | Switch between the app's windows |
| Left click on the keyboard widget | Next layout |

## Menu

The right-click menu has the app's open windows, your own commands, and
"New window", "Close" and "Force quit". Force quit kills the process right
away, so unsaved work is lost. Escape or a click outside closes the menu.

Add commands in the config. They run with `/bin/sh -c`:

    menu.firefox = Private window | firefox --private-window
    menu.battery = Suspend | systemctl suspend
    menu.* = Screenshot | scrot ~/screenshot.png

The name after `menu.` is the same as in `item`: a `.desktop` file name or a
widget. For an app without a `.desktop` file, use its window class. `menu.*`
adds the command to every app, but not to widgets.

## Icons

`icon.<desktop file name> = <path or name>` in the config sets a custom icon.
PNG files in `~/.config/fridock/icons` and `~/.icons` are found by name before
the icon theme.

Only PNG is supported. If an app ships only an SVG, the dock uses the icon of
its open window, or a tile with the first letter of its name.

## Limits

No drag and drop: the dock is edited in the config file.
The edge trigger is off while a fullscreen window is active.
