# fridock

A small auto-hiding dock for X11, written in Go. It talks to the X server
directly, so the binary is static and needs no GTK, Cairo or other system
libraries.

- Launcher and window list in one: an open app highlights its own icon.
  Apps that are not in the dock get a temporary icon.
- Auto-hide, transparency, custom icons, tooltips.
- Clock, battery, keyboard layout, Wi-Fi and volume widgets.
- Uses about 10 MB of memory, and does not wake up on its own while hidden.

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
| Left click on the Wi-Fi widget | Its menu, the same as right click |
| Left click on the volume widget | Mute or unmute |
| Wheel on the volume widget | Change the volume by 5%: down is louder, up is quieter |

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

## Wi-Fi

`item = wifi` shows whether Wi-Fi is connected. Opening its menu starts a scan.
From the menu you can join a network, disconnect, and turn Wi-Fi off and on.

The widget uses NetworkManager (through `nmcli`) if it is running, and the
control socket of `wpa_supplicant` otherwise. The NetworkManager part has only
been tested against a fake `nmcli`.

For `wpa_supplicant`, the config file needs these two lines, and you must be in
the group it names:

    ctrl_interface=DIR=/run/wpa_supplicant GROUP=netdev
    update_config=1

The file holds passwords, so make it readable by root only (`chmod 600`).
Turning Wi-Fi off and on needs write access to `/dev/rfkill`.

WPA-Enterprise and WEP networks can be joined only if they are already set up.

## Volume

`item = volume` shows the volume of the default output in percent, crossed out
when muted. The wheel does not go above 100%. It needs PipeWire with WirePlumber
and uses `wpctl`.

## Icons

`icon.<desktop file name> = <path or name>` in the config sets a custom icon.
PNG files in `~/.config/fridock/icons` and `~/.icons` are found by name before
the icon theme.

Only PNG is supported. If an app ships only an SVG, the dock uses the icon of
its open window, or a tile with the first letter of its name.

## Limits

No drag and drop: the dock is edited in the config file.
The edge trigger is off while a fullscreen window is active.
